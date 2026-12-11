/*
Copyright 2024 The Beskar7 Authors.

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

package controllers

import (
	"regexp"

	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/time/rate"
)

// validateBootURL rejects values that could break out of a single
// space-delimited kernel cmdline parameter. Closes the cmdline-injection vector
// (SEC-7): a value with whitespace/control chars or a non-http(s) scheme could
// inject or override beskar7.* params rendered into the /boot iPXE script.
func validateBootURL(field, raw string) error {
	if strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return fmt.Errorf("%s contains whitespace or control characters", field)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s is not a valid http(s) URL", field)
	}
	return nil
}

// formatBootif converts an iPXE ${net0/mac} value (colon-separated, e.g.
// "52:54:00:12:34:56") to the pxelinux BOOTIF form read by the inspector from
// /proc/cmdline ("01-52-54-00-12-34-56"). The leading "01-" is the ARP hardware
// type for Ethernet (RFC 5227). Returns ("", false) for an empty or
// malformed MAC — the BOOTIF token is simply omitted (omit-on-invalid is correct
// because BOOTIF is an optional hint; the inspector falls back to single-NIC
// selection when it is absent). Unlike the CRD-backed beskar7.* params, the
// `mac` query value has NO admission-time validation, so this regexp is the
// SOLE guard against cmdline injection: it admits no whitespace or separator
// other than ':' (and Go's `$` does not match before a trailing newline), so a
// malformed or injection-attempt mac is dropped and never reaches the cmdline.
func formatBootif(mac string) (string, bool) {
	if mac == "" || !bootifMACPattern.MatchString(mac) {
		return "", false
	}
	// Replace colons with dashes and lowercase the whole string.
	dashed := strings.ToLower(strings.ReplaceAll(mac, ":", "-"))
	return "01-" + dashed, true
}

// validateBootDigest rejects a digest that does not match the contract §5/§8.1
// canonical form. Defence-in-depth (SEC-7) on top of the CRD pattern: operates
// on the value actually rendered, not the value admitted.
func validateBootDigest(raw string) error {
	if raw == "" {
		return fmt.Errorf("no target image digest: spec.targetImageDigest is unset and spec.targetImageDigestURL has not been resolved into status.targetImageDigest")
	}
	if !bootDigestPattern.MatchString(raw) {
		return fmt.Errorf("target image digest is not a valid sha256 digest (must match ^sha256:[0-9a-f]{64}$)")
	}
	return nil
}

// validateProviderID rejects a value that does not match the canonical
// b7://<namespace>/<name> ProviderID form (contract v4.2 §5, GA-CONTRACT-FREEZE
// §3.4). Defence-in-depth (SEC-7) on the value actually rendered onto the
// kernel cmdline, mirroring validateBootDigest / validateStaticIP.
//
// Unlike TargetImageURL/StaticIP/TargetDisk (operator-supplied, CRD-admitted),
// the value validated here is always controller-computed — providerID(ph.Namespace,
// ph.Name) — from Kubernetes object names that are already DNS-1123-validated
// at admission. This guard can therefore never actually reject a
// production-computed value; it is defence-in-depth against a hypothetical
// future regression in providerID() itself, not a behavioral safety net for
// operator-controlled input (see GA-P2-VALIDATION.md §1.7).
func validateProviderID(raw string) error {
	if !providerIDPattern.MatchString(raw) {
		return fmt.Errorf("provider ID %q does not match the expected form %s<namespace>/<name> (^b7://[a-z0-9.-]+/[a-z0-9.-]+$)", raw, ProviderIDPrefix)
	}
	return nil
}

// validateBootDisk rejects a non-empty disk value that contains whitespace or
// control characters or falls outside the CRD-permitted character set. Defence-
// in-depth (SEC-7 posture) on the value actually rendered onto the kernel
// cmdline. An empty string is accepted — the field is optional (contract §5
// beskar7.disk, §9.1 step 2).
func validateBootDisk(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return fmt.Errorf("TargetDisk contains whitespace or control characters")
	}
	if !bootDiskPattern.MatchString(raw) {
		return fmt.Errorf("TargetDisk contains characters outside the permitted set (^[A-Za-z0-9._:/+-]+$)")
	}
	return nil
}

// validateStaticIP rejects a non-empty static IP value that does not match the
// contract v3 §5 beskar7.ip kernel-ip= subset shape, or that contains whitespace
// or control characters (cmdline injection guard, SEC-7, C-1a). An empty string
// is accepted — the field is optional; when empty no beskar7.ip token is rendered.
//
// The anchored staticIPPattern match is the primary guard: it admits only
// `[0-9.:]` and the <ip>::[<gw>]:<mask>[:<dns>] structure, so a matching value
// is guaranteed whitespace-free and cannot contain cmdline separators or inject
// additional parameters. The explicit whitespace/control check is belt-and-
// suspenders — the regex already excludes them, but the explicit check documents
// the intent (same pattern as validateBootDisk).
func validateStaticIP(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return fmt.Errorf("StaticIP contains whitespace or control characters")
	}
	if !staticIPPattern.MatchString(raw) {
		return fmt.Errorf("StaticIP does not match the expected format <ip>::[<gw>]:<mask>[:<dns>] (^([0-9]{1,3}\\.){3}[0-9]{1,3}::(([0-9]{1,3}\\.){3}[0-9]{1,3})?:(([0-9]{1,3}\\.){3}[0-9]{1,3}|[0-9]{1,2})(:([0-9]{1,3}\\.){3}[0-9]{1,3})?$)")
	}
	return nil
}

// maxConsoles is the most console= parameters rendered, matching the CRD's MaxItems.
const maxConsoles = 4

// validateConsole rejects spec.inspector.console values that could break out
// of a console= kernel parameter (SEC-7, C-1a), on top of the CRD pattern
// (C-1b). An empty list is valid and renders nothing.
func validateConsole(values []string) error {
	if len(values) > maxConsoles {
		return fmt.Errorf("spec.inspector.console has %d entries, more than %d", len(values), maxConsoles)
	}
	for _, v := range values {
		if strings.ContainsFunc(v, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) {
			return fmt.Errorf("spec.inspector.console entry contains whitespace or control characters")
		}
		if !consolePattern.MatchString(v) {
			return fmt.Errorf("spec.inspector.console entry %q does not match %s", v, consolePattern)
		}
	}
	return nil
}

// allowIP returns true if the given client IP is within its rate-limit budget.
// Uses golang.org/x/time/rate (already an indirect dep via client-go), keyed
// by IP in a bounded sync.Map-style map. Stale entries are opportunistically
// evicted after bootIPRateLimiterTTL to bound memory growth.
func (h *BootHandler) allowIP(ip string) bool {
	h.ipLimitersMu.Lock()
	defer h.ipLimitersMu.Unlock()

	if h.ipLimiters == nil {
		h.ipLimiters = make(map[string]*ipEntry)
	}

	entry, ok := h.ipLimiters[ip]
	if !ok {
		entry = &ipEntry{
			limiter: rate.NewLimiter(bootIPRateLimitRPS, bootIPRateLimitBurst),
		}
		h.ipLimiters[ip] = entry
	}
	entry.lastSeen = time.Now()

	// Opportunistic eviction: scan for entries idle beyond TTL. Amortised O(n)
	// where n is the number of active IPs on the provisioning network; typically
	// small (one entry per host being booted concurrently).
	for k, e := range h.ipLimiters {
		if k != ip && time.Since(e.lastSeen) > bootIPRateLimiterTTL {
			delete(h.ipLimiters, k)
		}
	}

	return entry.limiter.Allow()
}

// remoteAddrToIP extracts the IP portion from an "ip:port" RemoteAddr.
// Falls back to the full string on parse failure so rate limiting still
// operates (the key is stable per connection either way). SplitHostPort is
// used rather than a manual scan for the last colon so that IPv6 peers
// ("[2001:db8::1]:443") yield a bare address instead of a bracketed one.
func remoteAddrToIP(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}

// clientIP returns the address this request should be rate-limited under.
//
// The peer address is used unless the peer is itself one of the operator's
// configured trusted proxies. X-Forwarded-For is attacker-controlled on a route
// with no bearer gate: believing it unconditionally would let a single caller
// mint unlimited distinct buckets and neutralise the limiter entirely, so the
// header is ignored until an operator states which hops may set it.
//
// When the peer is trusted, the right-most entry that is not itself a trusted
// proxy wins. Proxies append on the right, so any entries a client prepends sit
// to the left of the ones our own hops added and can never be selected. If the
// header is absent, malformed, or lists only trusted hops, the peer address is
// used — the safe direction, since it can only over-attribute to one bucket.
func (h *BootHandler) clientIP(r *http.Request) string {
	peer := remoteAddrToIP(r.RemoteAddr)
	if len(h.Config.TrustedProxies) == 0 {
		return peer
	}
	peerIP := net.ParseIP(peer)
	if peerIP == nil || !ipInAny(peerIP, h.Config.TrustedProxies) {
		return peer
	}

	var hops []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				hops = append(hops, trimmed)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		ip := net.ParseIP(hops[i])
		if ip == nil || ipInAny(ip, h.Config.TrustedProxies) {
			continue
		}
		return ip.String()
	}
	return peer
}

// ParseTrustedProxies turns a comma-separated list of CIDRs into networks for
// BootHandlerConfig.TrustedProxies. A bare address is accepted and treated as a
// single-host network ("10.0.0.7" == "10.0.0.7/32"), because that is what an
// operator naturally writes for one load balancer.
//
// An empty string yields no networks, which disables X-Forwarded-For parsing.
// Malformed input is an error rather than a skipped entry: silently dropping a
// CIDR would leave the limiter quietly mis-attributing every request to one
// bucket, which is exactly the failure this setting exists to prevent.
func ParseTrustedProxies(list string) ([]*net.IPNet, error) {
	var nets []*net.IPNet
	for _, raw := range strings.Split(list, ",") {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			nets = append(nets, network)
			continue
		}
		ip := net.ParseIP(entry)
		if ip == nil {
			return nil, fmt.Errorf("trusted proxy %q is neither a CIDR nor an IP address", entry)
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return nets, nil
}

// ipInAny reports whether ip falls inside any of the given networks.
func ipInAny(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// bootDigestPattern is compiled once at init time. It accepts only the
// canonical contract §5/§8.1 form: "sha256:" followed by exactly 64
// lowercase-hex characters. A value matching this pattern contains no
// whitespace or control characters, so the pattern match alone is a
// sufficient and stronger guard against cmdline injection (SEC-7 posture).
var bootDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// bootDiskPattern is compiled once at init time. It accepts device paths and
// kernel names that contain only the character set permitted by the CRD
// +kubebuilder:validation:Pattern marker. An empty string is valid (the field
// is optional). A value matching this pattern contains no whitespace or
// control characters (SEC-7 posture).
var bootDiskPattern = regexp.MustCompile(`^[A-Za-z0-9._:/+-]+$`)

// bootifMACPattern matches the colon-separated MAC form produced by iPXE's
// ${net0/mac} expansion: exactly six lowercase-or-uppercase hex octets
// separated by colons. Accepts no whitespace, no dashes — those only appear
// in the pxelinux BOOTIF output form produced by formatBootif, not in the
// iPXE query param. (SEC-7 posture: unrecognised shape → omit, don't inject.)
var bootifMACPattern = regexp.MustCompile(`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)

// providerIDPattern is compiled once at init time. It accepts only the
// canonical ProviderID form rendered by providerID() / stamped onto
// Beskar7Machine.Spec.ProviderID: "b7://" followed by a namespace segment and
// a name segment, each restricted to lowercase RFC 1123 label characters.
var providerIDPattern = regexp.MustCompile(`^b7://[a-z0-9.-]+/[a-z0-9.-]+$`)

// consolePattern matches one console= value: a device name such as tty0,
// ttyS1 or hvc0, with optional serial options such as 115200n8. It is the
// CRD's items pattern for spec.inspector.console, kept equal by
// TestConsolePattern_MatchesCRD, and admits no whitespace, "=" or "/", so a
// matching value cannot inject another parameter (SEC-7).
var consolePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,15}(,[0-9]{1,7}([noe][5-8]?r?)?)?$`)

// staticIPPattern is compiled once at init time. It admits only the
// kernel ip= subset shape the inspector accepts:
//
//	<ip>::[<gw>]:<mask>[:<dns>]
//
// where <ip>, <gw>, <dns> are dotted IPv4 and <mask> is either a dotted IPv4
// netmask or a bare CIDR prefix-length integer (0–32 as one or two digits).
// The pattern is anchored (Go regexp `$` does not match before a trailing `\n`,
// so `^...$` is newline-safe — no whitespace or separator injection is possible
// for a matching value). This is the C-1a handler-side guard for SEC-7; the
// matching CRD +kubebuilder:validation:Pattern is C-1b (defence-in-depth at
// admission time).
//
// The pattern accepts only `[0-9.:]` characters and the expected structure,
// so a matching value is guaranteed whitespace-free and cannot contain cmdline
// separators. Octet-range validation is left to the inspector (contract §5);
// the controller's job is injection-safety + basic shape.
var staticIPPattern = regexp.MustCompile(`^([0-9]{1,3}\.){3}[0-9]{1,3}::(([0-9]{1,3}\.){3}[0-9]{1,3})?:(([0-9]{1,3}\.){3}[0-9]{1,3}|[0-9]{1,2})(:([0-9]{1,3}\.){3}[0-9]{1,3})?$`)
