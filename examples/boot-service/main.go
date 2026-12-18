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

// Command boot-service is an optional reference implementation of the dynamic boot service that
// docs/ipxe-setup.md describes. It is an example, not part of the controller.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
)

const (
	defaultListenAddress = ":8443"
	readHeaderTimeout    = 10 * time.Second
	shutdownTimeout      = 10 * time.Second
)

// options are the command-line settings.
type options struct {
	listen        string
	certFile      string
	keyFile       string
	hostsPath     string
	controllerURL string
	selfURL       string
}

// validate reports the first missing required setting; newServer checks the URLs.
func (o options) validate() error {
	if o.certFile == "" || o.keyFile == "" || o.hostsPath == "" {
		return errors.New("--tls-cert, --tls-key and --hosts are required")
	}
	return nil
}

func main() {
	var opts options
	flag.StringVar(&opts.listen, "listen", defaultListenAddress, "address to serve HTTPS on")
	flag.StringVar(&opts.certFile, "tls-cert", "", "certificate file, signed by a CA the iPXE build trusts")
	flag.StringVar(&opts.keyFile, "tls-key", "", "private key file of the certificate")
	flag.StringVar(&opts.hostsPath, "hosts", "", "YAML file that maps NIC MAC addresses to PhysicalHosts")
	flag.StringVar(&opts.controllerURL, "controller-url", "",
		"https base URL of the Beskar7 callback endpoint as hosts reach it, e.g. https://192.0.2.10:8082")
	flag.StringVar(&opts.selfURL, "self-url", "",
		"https URL of this service as iPXE reaches it, e.g. https://boot.example:8443/")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log, opts); err != nil {
		log.Error("boot service stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger, opts options) error {
	if err := opts.validate(); err != nil {
		return err
	}
	hosts, err := loadHosts(opts.hostsPath)
	if err != nil {
		return err
	}
	cfg, err := config.GetConfig()
	if err != nil {
		return err
	}
	// A direct client: every request reads the Secret by name, which needs only the get verb.
	reader, err := client.New(cfg, client.Options{})
	if err != nil {
		return err
	}
	handler, err := newServer(serverParams{
		Hosts:         hosts,
		Reader:        reader,
		ControllerURL: opts.controllerURL,
		SelfURL:       opts.selfURL,
		Log:           log,
	})
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              opts.listen,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	log.Info("serving", "listen", opts.listen, "hosts", len(hosts))
	if err := srv.ListenAndServeTLS(opts.certFile, opts.keyFile); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
