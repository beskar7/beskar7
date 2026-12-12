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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	inspectFixtureNamespace = "inspect-ns"
	inspectFixtureHost      = "inspect-host"
	inspectFixtureRunID     = "run-1"
	inspectFixtureToken     = "inspect-token"
	inspectFixtureNonce     = "inspect-nonce"
	inspectFixtureMachine   = "inspect-machine"
)

// onboardingHost returns an unclaimed host booting the onboarding run runID.
func onboardingHost(runID string) *infrav1.PhysicalHost {
	host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{
		Name:      inspectFixtureHost,
		Namespace: inspectFixtureNamespace,
		UID:       types.UID("inspect-host-uid"),
	}}
	host.Status.State = infrav1.StateOnboarding
	host.Status.Inspection = &infrav1.InspectionStatus{
		Phase: infrav1.InspectionPhaseBooting,
		RunID: runID,
	}
	return host
}

// inspectCredentialData returns a Secret's data holding inspect credentials bound to runID.
func inspectCredentialData(runID string) map[string][]byte {
	data := boundCredentialData("", inspectFixtureToken, time.Hour, inspectFixtureNonce, 10*time.Minute)
	delete(data, bootstrapConsumerSecretKey)
	data[bootstrapPurposeSecretKey] = []byte(credentialPurposeInspect)
	data[bootstrapRunIDSecretKey] = []byte(runID)
	return data
}

// fakeReader returns a fake client holding objs.
func fakeReader(objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(objs...).Build()
}

// hostRequest returns a request to route for host, carrying token.
func hostRequest(method, route, token string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/"+route+"/"+inspectFixtureNamespace+"/"+inspectFixtureHost, nil)
	req.SetPathValue("namespace", inspectFixtureNamespace)
	req.SetPathValue("hostName", inspectFixtureHost)
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

var _ = Describe("Purpose-scoped callback credentials", func() {
	Describe("forProvision", func() {
		It("counts a Secret an older release wrote as a claim's only with a consumer", func() {
			Expect(bootstrapCredentials{purpose: credentialPurposeProvision, consumer: "m"}.forProvision()).To(BeTrue())
			Expect(bootstrapCredentials{consumer: "m"}.forProvision()).To(BeTrue(), "a run in flight survives the upgrade")
			Expect(bootstrapCredentials{token: "t"}.forProvision()).To(BeFalse(), "no purpose and no consumer grants nothing")
			Expect(bootstrapCredentials{purpose: credentialPurposeInspect}.forProvision()).To(BeFalse())
			Expect(bootstrapCredentials{purpose: credentialPurposeClean}.forProvision()).To(BeFalse())
			Expect(bootstrapCredentials{purpose: "something-else", consumer: "m"}.forProvision()).To(BeFalse())
		})
	})

	Describe("boundInspectCredentials", func() {
		It("returns the credentials of the host's current onboarding run", func() {
			host := onboardingHost(inspectFixtureRunID)
			secret := credentialSecret(host, inspectCredentialData(inspectFixtureRunID))
			creds, err := boundInspectCredentials(ctx, fakeReader(secret), host)
			Expect(err).NotTo(HaveOccurred())
			Expect(creds.token).To(Equal(inspectFixtureToken))
			Expect(creds.runID).To(Equal(inspectFixtureRunID))
		})

		DescribeTable("refuses",
			func(mutateHost func(*infrav1.PhysicalHost), mutateData func(map[string][]byte)) {
				host := onboardingHost(inspectFixtureRunID)
				data := inspectCredentialData(inspectFixtureRunID)
				secret := credentialSecret(host, data)
				mutateHost(host)
				mutateData(data)
				_, err := boundInspectCredentials(ctx, fakeReader(secret), host)
				Expect(err).To(HaveOccurred())
			},
			Entry("a claimed host", func(h *infrav1.PhysicalHost) {
				h.Spec.ConsumerRef = &corev1.ObjectReference{Name: inspectFixtureMachine}
			}, func(map[string][]byte) {}),
			Entry("a host that is not Onboarding", func(h *infrav1.PhysicalHost) {
				h.Status.State = infrav1.StateAvailable
			}, func(map[string][]byte) {}),
			Entry("a run that is no longer booting", func(h *infrav1.PhysicalHost) {
				h.Status.Inspection.Phase = infrav1.InspectionPhaseComplete
			}, func(map[string][]byte) {}),
			Entry("a host with no run ID", func(h *infrav1.PhysicalHost) {
				h.Status.Inspection.RunID = ""
			}, func(map[string][]byte) {}),
			Entry("credentials of an earlier run", func(h *infrav1.PhysicalHost) {
				h.Status.Inspection.RunID = "run-2"
			}, func(map[string][]byte) {}),
			Entry("a claim's credentials", func(*infrav1.PhysicalHost) {}, func(d map[string][]byte) {
				d[bootstrapPurposeSecretKey] = []byte(credentialPurposeProvision)
			}),
			Entry("a cleaning run's credentials", func(*infrav1.PhysicalHost) {}, func(d map[string][]byte) {
				d[bootstrapPurposeSecretKey] = []byte(credentialPurposeClean)
			}),
			Entry("credentials with no purpose", func(*infrav1.PhysicalHost) {}, func(d map[string][]byte) {
				delete(d, bootstrapPurposeSecretKey)
			}),
			Entry("inspect credentials that name a consumer", func(*infrav1.PhysicalHost) {}, func(d map[string][]byte) {
				d[bootstrapConsumerSecretKey] = []byte(inspectFixtureMachine)
			}),
		)

		It("refuses a Secret the host does not own", func() {
			host := onboardingHost(inspectFixtureRunID)
			secret := unownedCredentialSecret(host.Namespace, host.Name, inspectCredentialData(inspectFixtureRunID))
			_, err := boundInspectCredentials(ctx, fakeReader(secret), host)
			Expect(err).To(MatchError(errBootstrapSecretNotOwned))
		})
	})

	Describe("an inspect token on every route", func() {
		var (
			host   *infrav1.PhysicalHost
			reader client.Client
			claims claimReader
		)

		BeforeEach(func() {
			host = onboardingHost(inspectFixtureRunID)
			reader = fakeReader(host, credentialSecret(host, inspectCredentialData(inspectFixtureRunID)))
			claims = claimReader{Reader: reader}
		})

		It("is accepted by /inspection, and only with the run's own token", func() {
			verify := newInspectionTokenVerifier(claims, ctrl.Log)
			Expect(verify(inspectFixtureToken, hostRequest(http.MethodPost, "inspection", inspectFixtureToken))).To(Succeed())
			Expect(verify("other", hostRequest(http.MethodPost, "inspection", "other"))).NotTo(Succeed())
		})

		DescribeTable("is refused by the claim-only routes",
			func(method, route string) {
				verify := newBearerTokenVerifier(claims, ctrl.Log)
				Expect(verify(inspectFixtureToken, hostRequest(method, route, inspectFixtureToken))).NotTo(Succeed())
			},
			Entry("/bootstrap", http.MethodGet, "bootstrap"),
			Entry("/network-data", http.MethodGet, "network-data"),
			Entry("/provisioned", http.MethodPost, "provisioned"),
			Entry("/provision-failed", http.MethodPost, "provision-failed"),
		)

		DescribeTable("is refused by the cleaning routes",
			func(route string) {
				verify := newCleaningTokenVerifier(reader, ctrl.Log)
				Expect(verify(inspectFixtureToken, hostRequest(http.MethodPost, route, inspectFixtureToken))).NotTo(Succeed())
			},
			Entry("/cleaned", "cleaned"),
			Entry("/clean-failed", "clean-failed"),
		)

		It("never gets a 200 from /bootstrap, even past the middleware", func() {
			w := httptest.NewRecorder()
			handler := &BootstrapHandler{Client: reader, Log: ctrl.Log}
			handler.ServeHTTP(w, hostRequest(http.MethodGet, "bootstrap", inspectFixtureToken))
			Expect(w.Code).To(Equal(http.StatusNotFound))
		})

		It("is refused by /bootstrap on a host claimed while it still holds the run's Secret", func() {
			host.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       inspectFixtureMachine,
				Namespace:  inspectFixtureNamespace,
			}
			machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{
				Name:      inspectFixtureMachine,
				Namespace: inspectFixtureNamespace,
			}}
			secret := credentialSecret(host, inspectCredentialData(inspectFixtureRunID))
			claimed := claimReader{Reader: fakeReader(host, machine, secret)}
			verify := newBearerTokenVerifier(claimed, ctrl.Log)
			Expect(verify(inspectFixtureToken, hostRequest(http.MethodGet, "bootstrap", inspectFixtureToken))).NotTo(Succeed())
		})
	})

	It("keeps /inspection open to a claim's token on a claimed host", func() {
		host := onboardingHost("")
		host.Status.State = infrav1.StateInspecting
		host.Spec.ConsumerRef = &corev1.ObjectReference{
			Kind:       "Beskar7Machine",
			APIVersion: InfrastructureAPIVersion,
			Name:       inspectFixtureMachine,
			Namespace:  inspectFixtureNamespace,
		}
		machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{
			Name:      inspectFixtureMachine,
			Namespace: inspectFixtureNamespace,
		}}
		data := boundCredentialData(inspectFixtureMachine, "claim-token", time.Hour, "n", time.Minute)
		claims := claimReader{Reader: fakeReader(host, machine, credentialSecret(host, data))}
		verify := newInspectionTokenVerifier(claims, ctrl.Log)
		Expect(verify("claim-token", hostRequest(http.MethodPost, "inspection", "claim-token"))).To(Succeed())
	})

	Describe("signal bindings", func() {
		const key, value = InspectionResultAnnotation, "cm"

		inspectCreds := func(runID string) bootstrapCredentials {
			return bootstrapCredentials{
				token:   inspectFixtureToken,
				nonce:   inspectFixtureNonce,
				purpose: credentialPurposeInspect,
				runID:   runID,
			}
		}
		signedBy := func(host *infrav1.PhysicalHost, creds bootstrapCredentials) *infrav1.PhysicalHost {
			binder, err := newCallbackBinder(host, creds)
			Expect(err).NotTo(HaveOccurred())
			signed := host.DeepCopy()
			binder.setAnnotation(signed, key, value, "")
			return signed
		}
		holds := func(host *infrav1.PhysicalHost, creds bootstrapCredentials) bool {
			binder, err := newCallbackBinder(host, creds)
			Expect(err).NotTo(HaveOccurred())
			return binder.holds(host, key, "")
		}

		It("holds under the run that signed it", func() {
			host := onboardingHost(inspectFixtureRunID)
			Expect(holds(signedBy(host, inspectCreds(inspectFixtureRunID)), inspectCreds(inspectFixtureRunID))).To(BeTrue())
		})

		It("does not hold under another run with the same token and nonce", func() {
			host := onboardingHost(inspectFixtureRunID)
			Expect(holds(signedBy(host, inspectCreds(inspectFixtureRunID)), inspectCreds("run-2"))).To(BeFalse())
		})

		It("is never replayed across purposes, even with the same token and nonce", func() {
			host := onboardingHost(inspectFixtureRunID)
			claim := bootstrapCredentials{
				token:    inspectFixtureToken,
				nonce:    inspectFixtureNonce,
				purpose:  credentialPurposeProvision,
				consumer: inspectFixtureMachine,
			}
			Expect(holds(signedBy(host, inspectCreds(inspectFixtureRunID)), claim)).To(BeFalse(), "inspect -> provision")
			Expect(holds(signedBy(host, claim), inspectCreds(inspectFixtureRunID))).To(BeFalse(), "provision -> inspect")
		})

		It("refuses inspect credentials with no run ID", func() {
			_, err := newCallbackBinder(onboardingHost(""), inspectCreds(""))
			Expect(err).To(MatchError(errCallbackBindingUnavailable))
		})

		It("signs a claim's signal exactly as before, so bindings in flight survive the upgrade", func() {
			host := onboardingHost("")
			creds := bootstrapCredentials{token: "t", nonce: "n", consumerUID: "machine-uid"}
			binder, err := newCallbackBinder(host, creds)
			Expect(err).NotTo(HaveOccurred())

			mac := hmac.New(sha256.New, []byte("t"))
			mac.Write([]byte(strings.Join([]string{
				"beskar7-callback-binding-v1", key, host.Namespace, host.Name, string(host.UID),
				"machine-uid", auth.Hash("n"), "", value,
			}, "\x00")))
			Expect(binder.mac(key, value, "")).To(Equal(hex.EncodeToString(mac.Sum(nil))))
		})
	})

	Describe("the controller's check of an accepted report", func() {
		const digest = "report-digest"

		var (
			host *infrav1.PhysicalHost
			r    *PhysicalHostReconciler
		)

		// accepted returns host carrying a report the handler signed with run-1's credentials.
		accepted := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
			creds := readBootstrapCredentials(credentialSecret(host, inspectCredentialData(inspectFixtureRunID)))
			binder, err := newCallbackBinder(host, creds)
			Expect(err).NotTo(HaveOccurred())
			signed := host.DeepCopy()
			binder.setAnnotation(signed, InspectionResultAnnotation, "cm", digest)
			return signed
		}

		BeforeEach(func() {
			host = onboardingHost(inspectFixtureRunID)
			secret := credentialSecret(host, inspectCredentialData(inspectFixtureRunID))
			r = &PhysicalHostReconciler{Client: fakeReader(secret), Scheme: k8sClient.Scheme()}
		})

		It("keeps a report accepted while booting after the run times out", func() {
			signed := accepted(host)
			signed.Status.Inspection.Phase = infrav1.InspectionPhaseTimeout
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackBound))
			Expect(signed.Annotations).To(HaveKey(InspectionResultAnnotation))
		})

		It("keeps it after the host has left Onboarding, while the token has not expired", func() {
			signed := accepted(host)
			signed.Status.State = infrav1.StateAvailable
			signed.Status.Inspection.Phase = infrav1.InspectionPhaseTimeout
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackBound))
		})

		// expiredRun stores run-1's credentials with a token that expired ago.
		expiredRun := func(ago time.Duration) {
			data := inspectCredentialData(inspectFixtureRunID)
			data[bootstrapTokenExpiresAtSecretKey] = credentialTime(time.Now().Add(-ago))
			r.Client = fakeReader(credentialSecret(host, data))
		}

		It("keeps it within the grace after the token expired", func() {
			expiredRun(inspectReportGrace / 2)
			signed := accepted(host)
			signed.Status.State = infrav1.StateAvailable
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackBound))
		})

		It("removes it once the token expired longer than the grace ago", func() {
			expiredRun(inspectReportGrace + time.Minute)
			signed := accepted(host)
			signed.Status.State = infrav1.StateAvailable
			signed.Status.Inspection.Phase = infrav1.InspectionPhaseComplete
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackRejected))
			Expect(signed.Annotations).NotTo(HaveKey(InspectionResultAnnotation))
		})

		It("removes it once the run's credentials were retired", func() {
			data := inspectCredentialData(inspectFixtureRunID)
			delete(data, bootstrapTokenSecretKey)
			delete(data, bootNonceSecretKey)
			signed := accepted(host)
			r.Client = fakeReader(credentialSecret(host, data))
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackRejected))
		})

		It("still refuses a new report at the door once the run has timed out", func() {
			timedOut := host.DeepCopy()
			timedOut.Status.Inspection.Phase = infrav1.InspectionPhaseTimeout
			_, err := boundInspectCredentials(ctx, r.Client, timedOut)
			Expect(err).To(MatchError(errNotOnboarding))
		})

		It("removes a report signed for another run", func() {
			signed := accepted(host)
			signed.Status.Inspection.RunID = "run-2"
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackRejected))
			Expect(signed.Annotations).NotTo(HaveKey(InspectionResultAnnotation))
		})

		It("removes it once the host is claimed", func() {
			signed := accepted(host)
			signed.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       inspectFixtureMachine,
				Namespace:  inspectFixtureNamespace,
			}
			Expect(r.verifyInspectionResult(ctx, ctrl.Log, signed, digest)).To(Equal(callbackRejected))
		})
	})

	Describe("mintInspectCredentials and retireInspectCredentials", func() {
		var (
			host *infrav1.PhysicalHost
			r    *PhysicalHostReconciler
		)

		stored := func() bootstrapCredentials {
			secret := &corev1.Secret{}
			key := client.ObjectKey{Namespace: host.Namespace, Name: bootstrapTokenSecretName(host.Name)}
			Expect(r.Get(ctx, key, secret)).To(Succeed())
			return readBootstrapCredentials(secret)
		}

		BeforeEach(func() {
			host = onboardingHost(inspectFixtureRunID)
			r = &PhysicalHostReconciler{Client: fakeReader(host), Scheme: k8sClient.Scheme()}
		})

		It("mints credentials bound to the run, with no consumer, living the nonce lifetime plus the timeout", func() {
			before := time.Now()
			creds, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored().token).To(Equal(creds.token))
			Expect(stored().runID).To(Equal(inspectFixtureRunID))
			Expect(creds.purpose).To(Equal(credentialPurposeInspect))
			Expect(creds.runID).To(Equal(inspectFixtureRunID))
			Expect(creds.consumer).To(BeEmpty())
			lifetime := auth.BootNonceLifetime + DefaultOnboardingTimeout
			Expect(creds.tokenExpiresAt).To(BeTemporally("~", before.Add(lifetime), 2*time.Second))
			Expect(creds.nonceExpiresAt).To(BeTemporally("~", before.Add(auth.BootNonceLifetime), 2*time.Second))
		})

		It("returns the same credentials for the same run, and fresh ones for a new run", func() {
			first, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			again, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			Expect(again.token).To(Equal(first.token), "a restart mid-run must not lock out the booting host")

			next, err := r.mintInspectCredentials(ctx, host, "run-2")
			Expect(err).NotTo(HaveOccurred())
			Expect(next.token).NotTo(Equal(first.token))
			Expect(next.nonce).NotTo(Equal(first.nonce))
		})

		It("replaces a claim's credentials and drops their consumer", func() {
			data := boundCredentialData(inspectFixtureMachine, "claim-token", time.Hour, "n", time.Minute)
			data[bootstrapPurposeSecretKey] = []byte(credentialPurposeProvision)
			r.Client = fakeReader(host, credentialSecret(host, data))

			creds, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			Expect(creds.token).NotTo(Equal("claim-token"))
			Expect(stored().consumer).To(BeEmpty())
			Expect(stored().forProvision()).To(BeFalse())
		})

		It("mints fresh credentials when the stored nonce has expired", func() {
			data := inspectCredentialData(inspectFixtureRunID)
			data[bootNonceExpiresAtSecretKey] = credentialTime(time.Now().Add(-time.Minute))
			r.Client = fakeReader(host, credentialSecret(host, data))

			creds, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			Expect(creds.token).NotTo(Equal(inspectFixtureToken))
			Expect(creds.nonceValid(time.Now())).To(BeTrue())
		})

		It("refuses a host the API server has as claimed, even when given a stale unclaimed copy", func() {
			claimed := host.DeepCopy()
			claimed.Spec.ConsumerRef = &corev1.ObjectReference{Name: inspectFixtureMachine}
			data := boundCredentialData(inspectFixtureMachine, "claim-token", time.Hour, "n", time.Minute)
			r.Client = fakeReader(claimed, credentialSecret(host, data))

			_, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).To(MatchError(errOnboardingClaimedHost))
			Expect(stored().token).To(Equal("claim-token"), "the claim keeps its credentials")
		})

		It("refuses a claimed host and a missing run ID", func() {
			_, err := r.mintInspectCredentials(ctx, host, "")
			Expect(err).To(MatchError(errOnboardingNoRunID))

			host.Spec.ConsumerRef = &corev1.ObjectReference{Name: inspectFixtureMachine}
			_, err = r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).To(MatchError(errOnboardingClaimedHost))
		})

		It("refuses to write over a Secret the host does not own", func() {
			r.Client = fakeReader(host, unownedCredentialSecret(host.Namespace, host.Name, map[string][]byte{}))
			_, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).To(MatchError(errBootstrapSecretNotOwned))
		})

		It("expires the token and the nonce at once on retire, and never hands the token out again", func() {
			first, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())

			Expect(r.retireInspectCredentials(ctx, ctrl.Log, host)).To(Succeed())
			retired := stored()
			Expect(retired.token).To(BeEmpty(), "nothing can sign with the run's token afterwards")
			Expect(retired.nonce).To(BeEmpty())
			Expect(retired.tokenValid(time.Now())).To(BeFalse(), "no grace: the run is over")
			Expect(retired.nonceValid(time.Now())).To(BeFalse())
			Expect(host.Status.Bootstrap.ExpiresAt.Time).To(BeTemporally("~", retired.tokenExpiresAt, time.Second))

			again, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			Expect(again.token).NotTo(Equal(first.token))
		})

		It("leaves another run's credentials alone on retire", func() {
			_, err := r.mintInspectCredentials(ctx, host, inspectFixtureRunID)
			Expect(err).NotTo(HaveOccurred())
			before := stored()

			older := host.DeepCopy()
			older.Status.Inspection.RunID = "run-0"
			Expect(r.retireInspectCredentials(ctx, ctrl.Log, older)).To(Succeed())
			Expect(stored()).To(Equal(before))
		})

		It("leaves credentials of any other purpose alone on retire", func() {
			data := boundCredentialData(inspectFixtureMachine, "claim-token", time.Hour, "n", time.Minute)
			r.Client = fakeReader(host, credentialSecret(host, data))
			before := stored()

			Expect(r.retireInspectCredentials(ctx, ctrl.Log, host)).To(Succeed())
			Expect(stored()).To(Equal(before))
		})
	})
})
