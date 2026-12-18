/*
Copyright 2026 The Beskar7 Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"text/template"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// What the controller writes and serves; see controllers/bootstrap_credentials.go and docs/ipxe-setup.md.
const (
	bootstrapSecretSuffix = "-bootstrap-token"
	bootNonceSecretKey    = "plaintext-boot-nonce"
	controllerBootPath    = "/api/v1/boot/"
)

// What iPXE sends and expands.
const (
	macQueryKey    = "mac"
	ipxeMACSuffix  = "?mac=${net0/mac}"
	scriptMIMEType = "text/plain; charset=utf-8"
	httpsScheme    = "https"
)

// nonceRE matches the base64url alphabet the controller mints nonces in, so nothing else reaches a script.
var nonceRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var (
	errNoNonce  = errors.New("the host has no boot nonce; it is not being booted")
	errBadNonce = errors.New("the boot nonce has characters outside the base64url alphabet")
)

var chainBackScript = template.Must(template.New("chain-back").Parse(
	"#!ipxe\nchain {{.SelfURL}}" + ipxeMACSuffix + "\n"))

var bootScript = template.Must(template.New("boot").Parse(`#!ipxe
chain {{.BootURL}} || goto failed
exit
:failed
echo Chainloading the Beskar7 boot script failed; rebooting in 30 seconds
sleep 30
reboot
`))

// serverParams are the inputs of newServer.
type serverParams struct {
	Hosts         hostTable
	Reader        client.Reader
	ControllerURL string
	SelfURL       string
	Log           *slog.Logger
}

// server answers iPXE boot requests by chaining each known host to its controller boot URL.
type server struct {
	hosts         hostTable
	reader        client.Reader
	controllerURL string
	selfURL       string
	log           *slog.Logger
}

// newServer validates p and returns a server for it.
func newServer(p serverParams) (*server, error) {
	if len(p.Hosts) == 0 || p.Reader == nil || p.Log == nil {
		return nil, errors.New("hosts, reader and log are required")
	}
	controllerURL, err := httpsURL(p.ControllerURL)
	if err != nil {
		return nil, fmt.Errorf("controller URL: %w", err)
	}
	selfURL, err := httpsURL(p.SelfURL)
	if err != nil {
		return nil, fmt.Errorf("self URL: %w", err)
	}
	return &server{
		hosts:         p.Hosts,
		reader:        p.Reader,
		controllerURL: controllerURL,
		selfURL:       selfURL,
		log:           p.Log,
	}, nil
}

// httpsURL accepts an absolute https URL without query or fragment, and drops a trailing slash.
func httpsURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != httpsScheme || u.Host == "" {
		return "", fmt.Errorf("%q is not an absolute https URL; the response carries the boot nonce", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q has a query or fragment", raw)
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}

// ServeHTTP answers GET <self-url>[?mac=<mac>].
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rawMAC := r.URL.Query().Get(macQueryKey)
	if rawMAC == "" {
		// The DHCP filename cannot carry ${net0/mac}, so ask iPXE to come back with it.
		s.writeScript(w, chainBackScript, map[string]string{"SelfURL": s.selfURL})
		return
	}
	hw, err := net.ParseMAC(rawMAC)
	if err != nil {
		http.Error(w, "invalid mac", http.StatusBadRequest)
		return
	}
	host, ok := s.hosts[hw.String()]
	if !ok {
		s.log.Info("unknown MAC", "mac", hw.String())
		http.Error(w, "unknown mac", http.StatusNotFound)
		return
	}
	nonce, err := s.bootNonce(r.Context(), host)
	if err != nil {
		s.refuse(w, host, err)
		return
	}
	bootURL := s.controllerURL + controllerBootPath + url.PathEscape(host.Namespace) + "/" +
		url.PathEscape(host.Name) + "/" + nonce + ipxeMACSuffix
	s.log.Info("chaining host to its boot script", "mac", hw.String(), "host", host.String())
	s.writeScript(w, bootScript, map[string]string{"BootURL": bootURL})
}

// bootNonce reads the host's current nonce; it never caches one, since each is valid once and briefly.
func (s *server) bootNonce(ctx context.Context, host types.NamespacedName) (string, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: host.Namespace, Name: host.Name + bootstrapSecretSuffix}
	if err := s.reader.Get(ctx, key, secret); err != nil {
		return "", err
	}
	nonce := string(secret.Data[bootNonceSecretKey])
	if nonce == "" {
		return "", errNoNonce
	}
	if !nonceRE.MatchString(nonce) {
		return "", errBadNonce
	}
	return nonce, nil
}

// refuse answers a known host that cannot be chained; the log names the reason, never a credential.
func (s *server) refuse(w http.ResponseWriter, host types.NamespacedName, err error) {
	if apierrors.IsNotFound(err) || errors.Is(err, errNoNonce) {
		s.log.Info("host is not being booted", "host", host.String(), "reason", err.Error())
		http.Error(w, "host is not being booted", http.StatusNotFound)
		return
	}
	if errors.Is(err, errBadNonce) {
		s.log.Error("refusing an unexpected boot nonce", "host", host.String())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.log.Error("reading the boot nonce failed", "host", host.String(), "error", err.Error())
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// writeScript renders tmpl fully before writing, so a failure never sends half a script.
func (s *server) writeScript(w http.ResponseWriter, tmpl *template.Template, data map[string]string) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		s.log.Error("rendering an iPXE script failed", "error", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", scriptMIMEType)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}
