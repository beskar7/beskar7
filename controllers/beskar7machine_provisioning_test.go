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
	"context"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// Bootstrap data secret tests — envtest + unit level.
var _ = Describe("Beskar7Machine bootstrap data secret handling", func() {
	var (
		testNs       *corev1.Namespace
		physicalHost *infrav1.PhysicalHost
		b7machine    *infrav1.Beskar7Machine
		machine      *clusterv1.Machine
		r            *Beskar7MachineReconciler
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "bootstrap-test-"},
		}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

		// Create a PhysicalHost already associated (ConsumerRef set, State=InUse).
		physicalHost = &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "bootstrap-test-host",
				Namespace: testNs.Name,
			},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.1.200",
					CredentialsSecretRef: "irrelevant",
				},
			},
		}
		Expect(k8sClient.Create(ctx, physicalHost)).To(Succeed())
		physicalHost.Status.State = infrav1.StateInUse
		Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())

		b7machine = &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "bootstrap-test-b7machine",
				Namespace: testNs.Name,
			},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot-server/inspect.ipxe",
				TargetImageURL:     "http://boot-server/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}
		Expect(k8sClient.Create(ctx, b7machine)).To(Succeed())

		// Build a minimal CAPI Machine (no owner cluster; we only need Spec.Bootstrap).
		machine = &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "bootstrap-test-machine",
				Namespace: testNs.Name,
			},
			Spec: clusterv1.MachineSpec{
				ClusterName:       "fake-cluster",
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: "infrastructure.cluster.x-k8s.io", Kind: "Beskar7Machine", Name: "fixture"},
				Bootstrap:         clusterv1.Bootstrap{},
			},
		}

		r = &Beskar7MachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Log:    ctrl.Log.WithName("bootstrap-test"),
			RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
				return internalredfish.NewMockClient(), nil
			},
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	// expectHostUntouched checks the machine controller wrote nothing to the host:
	// no write at all since the fixture was built, and no bootstrap-url annotation.
	// The host derives its own bootstrap URL, so there is nothing to signal.
	expectHostUntouched := func() {
		ph := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, ph)).To(Succeed())
		Expect(ph.ResourceVersion).To(Equal(physicalHost.ResourceVersion), "the machine controller must not write the PhysicalHost here")
		Expect(ph.Annotations).NotTo(HaveKey(BootstrapURLAnnotation))
	}

	It("Should mark BootstrapDataReadyCondition=False/WaitingForBootstrapData when DataSecretName is nil", func() {
		By("Calling ensureBootstrapDataReady with no DataSecretName")
		// machine.Spec.Bootstrap.DataSecretName is nil (zero value)
		result, err := r.ensureBootstrapDataReady(ctx, r.Log, b7machine, machine)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30*time.Second),
			"should requeue after 30s while waiting for bootstrap data secret name")

		cond := conditions.Get(b7machine, infrav1.BootstrapDataReadyCondition)
		Expect(cond).NotTo(BeNil(), "BootstrapDataReadyCondition must be set")
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(infrav1.WaitingForBootstrapDataReason))

		By("Verifying the PhysicalHost was not touched")
		expectHostUntouched()
	})

	It("Should mark a terminal InfrastructureReady=False/BootstrapDataUnavailable when the named Secret is missing", func() {
		By("Setting DataSecretName to a non-existent secret")
		missingName := "does-not-exist"
		machine.Spec.Bootstrap.DataSecretName = &missingName

		result, err := r.ensureBootstrapDataReady(ctx, r.Log, b7machine, machine)

		By("Expecting a terminal (zero requeue, no error returned) result")
		Expect(err).NotTo(HaveOccurred(),
			"terminal failures must return nil error so CAPI surfaces the failure via conditions")
		Expect(result.IsZero()).To(BeTrue(),
			"terminal failure must not requeue")

		cond := conditions.Get(b7machine, infrav1.BootstrapDataReadyCondition)
		Expect(cond).NotTo(BeNil(), "BootstrapDataReadyCondition must be set")
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(infrav1.BootstrapDataUnavailableReason))

		Expect(b7machine.Status.Phase).NotTo(BeNil())
		Expect(*b7machine.Status.Phase).To(Equal(infrav1.PhaseFailed))
		infraCond := conditions.Get(b7machine, infrav1.InfrastructureReadyCondition)
		Expect(infraCond).NotTo(BeNil(), "InfrastructureReady condition must be set")
		Expect(infraCond.Status).To(Equal(metav1.ConditionFalse))
		Expect(infraCond.Reason).To(Equal(infrav1.BootstrapDataUnavailableReason))
		Expect(infraCond.Message).NotTo(BeEmpty())
	})

	It("Should set BootstrapDataReadyCondition=True and leave the PhysicalHost alone when Secret exists", func() {
		By("Creating the bootstrap data secret")
		secretName := "real-bootstrap-secret"
		bootstrapSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: testNs.Name,
			},
			Data: map[string][]byte{
				"value": []byte("#cloud-config\nhostname: test-node"),
			},
		}
		Expect(k8sClient.Create(ctx, bootstrapSecret)).To(Succeed())

		By("Setting DataSecretName on the Machine")
		machine.Spec.Bootstrap.DataSecretName = &secretName

		result, err := r.ensureBootstrapDataReady(ctx, r.Log, b7machine, machine)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsZero()).To(BeTrue(), "should return empty result when bootstrap data is ready")

		By("Verifying BootstrapDataReadyCondition=True")
		cond := conditions.Get(b7machine, infrav1.BootstrapDataReadyCondition)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))

		By("Verifying the machine signalled nothing to the PhysicalHost: the host derives its bootstrap URL itself")
		expectHostUntouched()
	})

	It("Should not write the bootstrap URL to the PhysicalHost even when the status URL is stale", func() {
		By("Pre-seeding Status.Bootstrap.URL to a value that differs from what the host would derive")
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
		physicalHost.Status.Bootstrap = &infrav1.BootstrapStatus{URL: "https://old.example.com:8082/api/v1/bootstrap/stale"}
		Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())

		By("Creating the bootstrap secret")
		secretName := "bootstrap-stale-url-secret"
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: testNs.Name},
			Data:       map[string][]byte{"value": []byte("data")},
		})).To(Succeed())
		machine.Spec.Bootstrap.DataSecretName = &secretName

		By("Calling ensureBootstrapDataReady")
		result, err := r.ensureBootstrapDataReady(ctx, r.Log, b7machine, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsZero()).To(BeTrue())

		By("Verifying no annotation was added and the status URL is the host reconciler's to change")
		ph := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, ph)).To(Succeed())
		Expect(ph.Annotations).NotTo(HaveKey(BootstrapURLAnnotation))
		Expect(ph.Status.Bootstrap).NotTo(BeNil())
		Expect(ph.Status.Bootstrap.URL).To(Equal("https://old.example.com:8082/api/v1/bootstrap/stale"))
	})
})

// Credential mint wiring (PR-5.2, D-006, D-029). ensureBootstrapCredentials
// stores both credentials, their expiries and the consumer binding in one
// write of the per-host Secret (labels, owner-ref), and writes nothing else:
// no annotation on the host and nothing in its status.
var _ = Describe("Beskar7Machine credential mint into the bound Secret (PR-5.2, D-029)", func() {
	var (
		testNs       *corev1.Namespace
		physicalHost *infrav1.PhysicalHost
		b7machine    *infrav1.Beskar7Machine
		r            *Beskar7MachineReconciler
		secretKey    types.NamespacedName
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "mint-token-test-"},
		}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

		physicalHost = &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "mint-token-host",
				Namespace: testNs.Name,
			},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.42.1",
					CredentialsSecretRef: "irrelevant",
				},
			},
		}
		Expect(k8sClient.Create(ctx, physicalHost)).To(Succeed())
		secretKey = types.NamespacedName{Namespace: testNs.Name, Name: bootstrapTokenSecretName(physicalHost.Name)}
		b7machine = &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Name: "mint-machine", Namespace: testNs.Name}}

		r = &Beskar7MachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Log:    ctrl.Log.WithName("mint-token-test"),
			RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
				return internalredfish.NewMockClient(), nil
			},
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	getSecret := func() *corev1.Secret {
		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, s)).To(Succeed())
		return s
	}
	getHost := func() *infrav1.PhysicalHost {
		ph := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(physicalHost), ph)).To(Succeed())
		return ph
	}

	It("creates the per-host Secret with both credentials, their expiries and the consumer, and writes nothing on the host", func() {
		statusBefore := physicalHost.Status.DeepCopy()
		now := time.Now()
		ensureCredentials(r, b7machine, physicalHost, now)

		s := getSecret()
		Expect(s.Type).To(Equal(corev1.SecretTypeOpaque))
		token, nonce := string(s.Data[bootstrapTokenSecretKey]), string(s.Data[bootNonceSecretKey])
		// 32 random bytes → base64.RawURLEncoding → 43 chars.
		Expect(token).To(HaveLen(43), "plaintext token length must match auth.MintToken's contract (43 chars)")
		Expect(nonce).To(HaveLen(43))
		Expect(nonce).NotTo(Equal(token), "the nonce and the bearer token are distinct secrets (D-009)")
		creds := readBootstrapCredentials(s)
		Expect(creds.consumer).To(Equal(b7machine.Name))
		Expect(creds.tokenIssuedAt).To(BeTemporally("~", now, time.Second))
		Expect(creds.tokenExpiresAt).To(BeTemporally("~", now.Add(auth.TokenLifetime), time.Second))
		Expect(creds.nonceExpiresAt).To(BeTemporally("~", now.Add(auth.BootNonceLifetime), time.Second))
		// Owner ref so the Secret is GC'd on host deletion.
		Expect(s.OwnerReferences).To(HaveLen(1))
		Expect(s.OwnerReferences[0].Kind).To(Equal("PhysicalHost"))
		Expect(s.OwnerReferences[0].Name).To(Equal(physicalHost.Name))
		// Labels for operator visibility + cleanup.
		Expect(s.Labels).To(HaveKeyWithValue(inspectionResultLabelOwnedBy, "beskar7-controller-manager"))
		Expect(s.Labels).To(HaveKeyWithValue(inspectionResultLabelHost, physicalHost.Name))

		By("writing nothing on the PhysicalHost: no annotation, no status, no plaintext")
		ph := getHost()
		Expect(ph.Annotations).NotTo(HaveKey(BootstrapTokenAnnotation))
		Expect(ph.Annotations).NotTo(HaveKey(BootNonceAnnotation))
		Expect(ph.Status.Bootstrap).To(Equal(statusBefore.Bootstrap),
			"the mint must not write PhysicalHost.Status — the PhysicalHost reconciler mirrors the Secret")
		encoded, err := json.Marshal(ph)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(encoded)).NotTo(ContainSubstring(token))
		Expect(string(encoded)).NotTo(ContainSubstring(nonce))
	})

	It("mints nothing when both credentials are bound to this machine and valid", func() {
		ensureCredentials(r, b7machine, physicalHost, time.Now())
		before := getSecret()

		ensureCredentials(r, b7machine, getHost(), time.Now())
		Expect(getSecret().ResourceVersion).To(Equal(before.ResourceVersion), "a valid, bound pair must not be rewritten")
	})

	It("re-mints only the nonce once its consume is recorded, keeping the bound token (single-use enforcement)", func() {
		ensureCredentials(r, b7machine, physicalHost, time.Now())
		first := readBootstrapCredentials(getSecret())

		By("recording the nonce's consume, as /boot does")
		ph := getHost()
		consumed := metav1.Now()
		ph.Status.Bootstrap = &infrav1.BootstrapStatus{BootNonceConsumedAt: &consumed, BootNonceConsumedHash: auth.Hash(first.nonce)}
		Expect(k8sClient.Status().Update(ctx, ph)).To(Succeed())

		ensureCredentials(r, b7machine, getHost(), time.Now())
		second := readBootstrapCredentials(getSecret())
		Expect(second.nonce).NotTo(Equal(first.nonce), "a consumed nonce is never reused")
		Expect(second.token).To(Equal(first.token), "the nonce mint must not replace the bearer token")
		Expect(second.tokenExpiresAt).To(Equal(first.tokenExpiresAt))
		Expect(second.consumer).To(Equal(b7machine.Name))
	})

	It("mints fresh credentials for a machine recreated under the same name", func() {
		first := b7machine.DeepCopy()
		first.UID = "uid-of-the-first-machine"
		ensureCredentials(r, first, physicalHost, time.Now())
		minted := readBootstrapCredentials(getSecret())
		Expect(minted.consumerUID).To(Equal(string(first.UID)))

		recreated := b7machine.DeepCopy()
		recreated.UID = "uid-of-the-recreated-machine"
		ensureCredentials(r, recreated, getHost(), time.Now())
		after := readBootstrapCredentials(getSecret())
		Expect(after.token).NotTo(Equal(minted.token),
			"a token the earlier machine's run may have exposed must not serve the new claim")
		Expect(after.nonce).NotTo(Equal(minted.nonce))
		Expect(after.consumer).To(Equal(recreated.Name))
		Expect(after.consumerUID).To(Equal(string(recreated.UID)))
	})
})

// The reuse decision reads only the Secret: nothing the PhysicalHost carries
// (its status mirror, its annotations) can make a credential look reusable.
var _ = Describe("bootstrapTokenReusable", func() {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	const consumer = "reuse-machine"
	bound := func() bootstrapCredentials {
		return bootstrapCredentials{token: "t", tokenExpiresAt: now.Add(10 * time.Minute), consumer: consumer}
	}

	It("reuses a token bound to this machine within its validity window", func() {
		Expect(bootstrapTokenReusable(bound(), consumer, now, 0)).To(BeTrue())
	})

	It("re-mints when the Secret holds no token", func() {
		creds := bound()
		creds.token = ""
		Expect(bootstrapTokenReusable(creds, consumer, now, 0)).To(BeFalse())
	})

	It("re-mints when the token has no expiry: a missing or unparseable key fails closed", func() {
		creds := bound()
		creds.tokenExpiresAt = time.Time{}
		Expect(bootstrapTokenReusable(creds, consumer, now, 0)).To(BeFalse())
	})

	It("re-mints when the expiry is in the past", func() {
		creds := bound()
		creds.tokenExpiresAt = now.Add(-time.Minute)
		Expect(bootstrapTokenReusable(creds, consumer, now, 0)).To(BeFalse())
	})

	It("re-mints when the expiry equals now (boundary)", func() {
		creds := bound()
		creds.tokenExpiresAt = now
		Expect(bootstrapTokenReusable(creds, consumer, now, 0)).To(BeFalse(),
			"now.Before(expiry) is false at equality — boundary must re-mint")
	})

	It("re-mints when the Secret is bound to another machine, so a token never outlives its claim (SEC-13)", func() {
		Expect(bootstrapTokenReusable(bound(), "next-machine", now, 0)).To(BeFalse())
	})

	It("re-mints when the Secret carries no binding", func() {
		creds := bound()
		creds.consumer = ""
		Expect(bootstrapTokenReusable(creds, consumer, now, 0)).To(BeFalse())
	})

	It("re-mints a token with no more life left than the margin it must still cover (D-031)", func() {
		Expect(bootstrapTokenReusable(bound(), consumer, now, 9*time.Minute)).To(BeTrue())
		Expect(bootstrapTokenReusable(bound(), consumer, now, 10*time.Minute)).To(BeFalse(), "boundary: exactly the margin left")
		Expect(bootstrapTokenReusable(bound(), consumer, now, 11*time.Minute)).To(BeFalse())
	})
})

var _ = Describe("bootNonceReusable", func() {
	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	const consumer = "reuse-machine"
	bound := func() bootstrapCredentials {
		return bootstrapCredentials{nonce: "n", nonceExpiresAt: now.Add(5 * time.Minute), consumer: consumer}
	}
	consumedAt := metav1.NewTime(now.Add(-time.Minute))

	It("reuses a bound, unexpired nonce nothing has consumed", func() {
		Expect(bootNonceReusable(bound(), nil, consumer, now)).To(BeTrue())
	})

	It("re-mints when the Secret holds no nonce", func() {
		creds := bound()
		creds.nonce = ""
		Expect(bootNonceReusable(creds, nil, consumer, now)).To(BeFalse())
	})

	It("re-mints when the nonce has no expiry: a missing or unparseable key fails closed", func() {
		creds := bound()
		creds.nonceExpiresAt = time.Time{}
		Expect(bootNonceReusable(creds, nil, consumer, now)).To(BeFalse())
	})

	It("re-mints when the expiry is in the past, or equals now", func() {
		creds := bound()
		creds.nonceExpiresAt = now.Add(-time.Second)
		Expect(bootNonceReusable(creds, nil, consumer, now)).To(BeFalse())
		creds.nonceExpiresAt = now
		Expect(bootNonceReusable(creds, nil, consumer, now)).To(BeFalse())
	})

	It("re-mints when the Secret is bound to another machine", func() {
		Expect(bootNonceReusable(bound(), nil, "next-machine", now)).To(BeFalse())
	})

	It("re-mints when the consume record names this nonce", func() {
		bs := &infrav1.BootstrapStatus{BootNonceConsumedAt: &consumedAt, BootNonceConsumedHash: auth.Hash("n")}
		Expect(bootNonceReusable(bound(), bs, consumer, now)).To(BeFalse(), "a consumed nonce is never reused")
	})

	It("reuses the nonce when the consume record names an earlier one", func() {
		bs := &infrav1.BootstrapStatus{BootNonceConsumedAt: &consumedAt, BootNonceConsumedHash: auth.Hash("earlier")}
		Expect(bootNonceReusable(bound(), bs, consumer, now)).To(BeTrue(),
			"Status.Bootstrap outlives a claim; an earlier cycle's record must not spend this nonce")
	})

	It("re-mints when a consume record names no nonce, since it might describe this one", func() {
		bs := &infrav1.BootstrapStatus{BootNonceConsumedAt: &consumedAt}
		Expect(bootNonceReusable(bound(), bs, consumer, now)).To(BeFalse())
	})

	It("ignores the hash and expiry the status mirror advertises", func() {
		past := metav1.NewTime(now.Add(-time.Hour))
		bs := &infrav1.BootstrapStatus{BootNonceHash: auth.Hash("something-else"), BootNonceExpiresAt: &past}
		Expect(bootNonceReusable(bound(), bs, consumer, now)).To(BeTrue())
	})
})

// Credential reuse is judged by the bound Secret alone.
//
// Dome lab, 2026-09-09: two active managers (leader election off) each minted a
// bearer token for the same host within a second and their writes interleaved —
// the per-host Secret ended up holding one manager's plaintext while
// Status.Bootstrap.TokenHash carried the other's hash, which the callback
// server then checked. The inspector booted with the Secret's plaintext, every
// callback was rejected and the machine hit InspectionTimedOut. Since D-029 the
// callback server checks the Secret and status only mirrors it, so there is no
// second copy to disagree with, and one machine's stale view cannot strand a
// host: triggerInspection reuses a credential only when the Secret is bound to
// this machine and holds it unexpired, and otherwise mints afresh in a single
// optimistic-locked write.
var _ = Describe("Beskar7Machine credential reuse is judged by the bound Secret alone", func() {
	var (
		testNs       *corev1.Namespace
		physicalHost *infrav1.PhysicalHost
		b7machine    *infrav1.Beskar7Machine
		r            *Beskar7MachineReconciler
		hostKey      types.NamespacedName
		secretKey    types.NamespacedName
	)

	mustMint := func() (plaintext, hash string) {
		p, h, err := auth.MintToken()
		Expect(err).NotTo(HaveOccurred())
		return p, h
	}

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "credential-reuse-test-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

		creds := bmcCredentialsSecretNamed(testNs.Name, "bmc-creds")
		Expect(k8sClient.Create(ctx, creds)).To(Succeed())

		physicalHost = &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: "reuse-host", Namespace: testNs.Name},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.77.1",
					CredentialsSecretRef: creds.Name,
				},
				ConsumerRef: &corev1.ObjectReference{
					Kind: "Beskar7Machine", APIVersion: InfrastructureAPIVersion,
					Name: "reuse-machine", Namespace: testNs.Name,
				},
			},
		}
		Expect(k8sClient.Create(ctx, physicalHost)).To(Succeed())
		hostKey = client.ObjectKeyFromObject(physicalHost)
		secretKey = types.NamespacedName{Namespace: testNs.Name, Name: bootstrapTokenSecretName(physicalHost.Name)}

		// triggerInspection only stamps Status.Phase on the machine; it does not
		// need to exist in the API server.
		b7machine = &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "reuse-machine", Namespace: testNs.Name},
		}

		r = &Beskar7MachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Log:    ctrl.Log.WithName("credential-reuse-test"),
			RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
				return internalredfish.NewMockClient(), nil
			},
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	// seedStatus plants a state and a Status.Bootstrap on the host and
	// refreshes the local copy so triggerInspection sees them.
	seedStatus := func(state string, bs *infrav1.BootstrapStatus) {
		Expect(k8sClient.Get(ctx, hostKey, physicalHost)).To(Succeed())
		physicalHost.Status.State = state
		physicalHost.Status.Bootstrap = bs
		Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())
		Expect(k8sClient.Get(ctx, hostKey, physicalHost)).To(Succeed())
	}
	// seedSecret plants the per-host Secret as an earlier mint — or an older
	// manager — left it: every release made the host its controller.
	seedSecret := func(data map[string][]byte) {
		Expect(k8sClient.Create(ctx, credentialSecret(physicalHost, data))).To(Succeed())
	}
	getCreds := func() bootstrapCredentials {
		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, s)).To(Succeed())
		return readBootstrapCredentials(s)
	}
	trigger := func() {
		_, err := r.triggerInspection(ctx, r.Log, b7machine, physicalHost)
		Expect(err).NotTo(HaveOccurred())
	}
	expectNoCredentialAnnotations := func() {
		ph := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, hostKey, ph)).To(Succeed())
		Expect(ph.Annotations).NotTo(HaveKey(BootstrapTokenAnnotation))
		Expect(ph.Annotations).NotTo(HaveKey(BootNonceAnnotation))
	}

	Context("bearer token", func() {
		It("reuses a token bound to this machine, whatever status advertises", func() {
			token, _ := mustMint()
			nonce, _ := mustMint()
			seedSecret(boundCredentialData(b7machine.Name, token, 30*time.Minute, nonce, 5*time.Minute))
			_, strayHash := mustMint()
			expired := metav1.NewTime(time.Now().Add(-time.Hour))
			seedStatus(infrav1.StateInUse, &infrav1.BootstrapStatus{TokenHash: strayHash, ExpiresAt: &expired})

			trigger()

			creds := getCreds()
			Expect(creds.token).To(Equal(token), "a bound, valid token must not be replaced")
			Expect(creds.nonce).To(Equal(nonce))
			expectNoCredentialAnnotations()
		})

		It("mints fresh credentials when the Secret is bound to the host's previous machine (SEC-13)", func() {
			token, _ := mustMint()
			nonce, _ := mustMint()
			seedSecret(boundCredentialData("previous-machine", token, 30*time.Minute, nonce, 5*time.Minute))

			trigger()

			creds := getCreds()
			Expect(creds.token).NotTo(Equal(token), "a token minted for another claim must never be reused")
			Expect(creds.nonce).NotTo(Equal(nonce))
			Expect(creds.consumer).To(Equal(b7machine.Name))
			Expect(creds.tokenValid(time.Now())).To(BeTrue())
			Expect(creds.nonceValid(time.Now())).To(BeTrue())
		})

		It("re-mints a bound token whose expiry is missing, however valid status says it is", func() {
			token, hash := mustMint()
			seedSecret(map[string][]byte{
				bootstrapTokenSecretKey:    []byte(token),
				bootstrapConsumerSecretKey: []byte(b7machine.Name),
			})
			future := metav1.NewTime(time.Now().Add(time.Hour))
			seedStatus(infrav1.StateInUse, &infrav1.BootstrapStatus{TokenHash: hash, ExpiresAt: &future})

			trigger()

			creds := getCreds()
			Expect(creds.token).NotTo(Equal(token), "a token with no expiry in the Secret never verifies, so it is replaced")
			Expect(creds.tokenValid(time.Now())).To(BeTrue())
		})

		It("mints when the Secret is missing, however valid status says the token is", func() {
			_, hash := mustMint()
			future := metav1.NewTime(time.Now().Add(time.Hour))
			seedStatus(infrav1.StateInUse, &infrav1.BootstrapStatus{TokenHash: hash, ExpiresAt: &future})

			trigger()

			creds := getCreds()
			Expect(creds.consumer).To(Equal(b7machine.Name))
			Expect(auth.Hash(creds.token)).NotTo(Equal(hash))
			Expect(creds.tokenValid(time.Now())).To(BeTrue())
			expectNoCredentialAnnotations()
		})
	})

	Context("boot nonce", func() {
		It("re-mints only the nonce when its expiry in the Secret has passed", func() {
			token, _ := mustMint()
			nonce, _ := mustMint()
			seedSecret(boundCredentialData(b7machine.Name, token, 30*time.Minute, nonce, -time.Second))

			trigger()

			creds := getCreds()
			Expect(creds.nonce).NotTo(Equal(nonce))
			Expect(creds.nonceValid(time.Now())).To(BeTrue())
			Expect(creds.token).To(Equal(token), "the nonce and the token have independent lifecycles")
		})

		It("mints a nonce when the bound Secret holds none", func() {
			token, _ := mustMint()
			seedSecret(boundCredentialData(b7machine.Name, token, 30*time.Minute, "", 0))

			trigger()

			creds := getCreds()
			Expect(creds.nonceValid(time.Now())).To(BeTrue())
			Expect(creds.token).To(Equal(token))
		})
	})

	// A Secret written before the consumer binding (D-029) is not carried
	// across the upgrade (BACKFILL-1): it is not bound to this machine, so it
	// is replaced like any other credential that is not. callback_credentials_test.go
	// runs the same host through the full reconcile, in every state.
	Context("a Secret written before the consumer binding", func() {
		It("mints fresh credentials for this machine, however valid status says the old ones are", func() {
			token, tokenHash := mustMint()
			nonce, nonceHash := mustMint()
			seedSecret(map[string][]byte{bootstrapTokenSecretKey: []byte(token), bootNonceSecretKey: []byte(nonce)})
			tokenExpiry := metav1.NewTime(time.Now().Add(40 * time.Minute).Truncate(time.Second))
			nonceExpiry := metav1.NewTime(time.Now().Add(3 * time.Minute).Truncate(time.Second))
			seedStatus(infrav1.StateInUse, &infrav1.BootstrapStatus{
				TokenHash: tokenHash, ExpiresAt: &tokenExpiry, BootNonceHash: nonceHash, BootNonceExpiresAt: &nonceExpiry,
			})

			trigger()

			creds := getCreds()
			Expect(creds.token).NotTo(Equal(token))
			Expect(creds.nonce).NotTo(Equal(nonce))
			Expect(creds.consumer).To(Equal(b7machine.Name))
			Expect(creds.tokenValid(time.Now())).To(BeTrue())
			Expect(creds.nonceValid(time.Now())).To(BeTrue())
		})
	})
})
