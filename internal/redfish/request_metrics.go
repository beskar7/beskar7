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

package redfish

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sort"
	"time"

	"github.com/stmcginnis/gofish/schemas"

	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

// observeRequest records one operation against a BMC. Defer it with a pointer to
// the operation's named error, so it sees the error the caller gets.
func observeRequest(operation internalmetrics.RedfishOperation, start time.Time, err *error) {
	internalmetrics.RecordRedfishRequest(operation, ClassifyFailure(*err), time.Since(start))
}

// ClassifyFailure names the kind of a failed BMC call for a metric label, or
// returns "" for a nil err. It only labels: whether to retry is
// IsTransientConnectionError's decision, and the two can differ, for example on
// a TLS alert from the BMC.
func ClassifyFailure(err error) internalmetrics.RedfishFailure {
	if err == nil {
		return internalmetrics.RedfishFailureNone
	}

	// CollectionError has no Unwrap; see IsTransientConnectionError.
	var collErr *schemas.CollectionError
	if errors.As(err, &collErr) {
		links := make([]string, 0, len(collErr.Failures))
		for link := range collErr.Failures {
			links = append(links, link)
		}
		sort.Strings(links)
		for _, link := range links {
			if kind := ClassifyFailure(collErr.Failures[link]); kind != internalmetrics.RedfishFailureNone && kind != internalmetrics.RedfishFailureOther {
				return kind
			}
		}
		return internalmetrics.RedfishFailureOther
	}

	var httpErr *schemas.Error
	if errors.As(err, &httpErr) {
		switch httpErr.HTTPReturnedStatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return internalmetrics.RedfishFailureAuth
		}
	}
	if errors.Is(err, context.Canceled) {
		return internalmetrics.RedfishFailureCanceled
	}
	if isTLSFailure(err) {
		return internalmetrics.RedfishFailureTLS
	}
	switch desc, transient := classifyTransient(err); {
	case desc == timedOut:
		return internalmetrics.RedfishFailureTimeout
	case transient:
		return internalmetrics.RedfishFailureUnreachable
	}
	return internalmetrics.RedfishFailureOther
}

func isTLSFailure(err error) bool {
	var (
		badCert *tls.CertificateVerificationError
		notTLS  tls.RecordHeaderError
		opErr   *net.OpError
	)
	if errors.As(err, &badCert) || errors.As(err, &notTLS) || errors.Is(err, http.ErrSchemeMismatch) {
		return true
	}
	// crypto/tls reports an alert, such as no common protocol version, as a
	// *net.OpError with one of these two operations.
	return errors.As(err, &opErr) && (opErr.Op == "remote error" || opErr.Op == "local error")
}
