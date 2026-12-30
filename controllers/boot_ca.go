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

package controllers

import (
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strings"
)

// Kernel parameters that carry the callback CA. A script has exactly one of them (contract section 5).
const (
	bootParamCA    = "beskar7.ca"
	bootParamCADER = "beskar7.ca-der"
)

const (
	pemTypeCertificate = "CERTIFICATE"
	// caDERSeparator is between the certificates of beskar7.ca-der; it is not in the base64 alphabet.
	caDERSeparator = ","
)

// callbackCADER returns the beskar7.ca-der value of a PEM bundle. beskar7.ca is base64 of the PEM text, which is base64
// already; this encodes the certificates once, so it is more than a quarter shorter.
func callbackCADER(bundle []byte) (string, error) {
	var certs []string
	for block, rest := pem.Decode(bundle); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == pemTypeCertificate {
			certs = append(certs, base64.StdEncoding.EncodeToString(block.Bytes))
		}
	}
	if len(certs) == 0 {
		return "", errors.New("the callback CA has no PEM certificate")
	}

	return strings.Join(certs, caDERSeparator), nil
}

// bootCAParam renders the CA parameter: beskar7.ca-der when caDER is set, else beskar7.ca.
func bootCAParam(caBase64, caDER string) string {
	if caDER != "" {
		return bootParamCADER + "=" + caDER
	}

	return bootParamCA + "=" + caBase64
}
