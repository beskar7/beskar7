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
	"fmt"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// Pure unit specs for the per-host bootstrap-token Secret (D-029); the
// envtest specs in callback_credentials_test.go drive it end to end.
var _ = Describe("bootstrap-token Secret credentials", func() {
	It("round-trips through the Secret, leaving keys it does not own alone", func() {
		issued := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
		want := bootstrapCredentials{
			token: "t", tokenIssuedAt: issued, tokenExpiresAt: issued.Add(time.Hour),
			nonce: "n", nonceExpiresAt: issued.Add(10 * time.Minute),
			consumer: "machine",
		}
		secret := &corev1.Secret{Data: map[string][]byte{"operator-note": []byte("kept")}}
		want.writeTo(secret)
		Expect(readBootstrapCredentials(secret)).To(Equal(want))
		Expect(secret.Data).To(HaveKeyWithValue("operator-note", []byte("kept")))
		Expect(secret.Data).To(HaveKeyWithValue(bootstrapTokenExpiresAtSecretKey, []byte("2026-09-25T13:00:00Z")))

		By("removing the key of a field that is empty")
		want.nonce, want.nonceExpiresAt = "", time.Time{}
		want.writeTo(secret)
		Expect(secret.Data).NotTo(HaveKey(bootNonceSecretKey))
		Expect(secret.Data).NotTo(HaveKey(bootNonceExpiresAtSecretKey))
	})

	It("reads a missing or malformed expiry as absent, so the credential never validates", func() {
		now := time.Now()
		for _, raw := range [][]byte{nil, []byte(""), []byte("soon"), []byte("2026-13-45T99:00:00Z"), []byte("1790000000")} {
			secret := &corev1.Secret{Data: map[string][]byte{
				bootstrapTokenSecretKey: []byte("t"),
				bootNonceSecretKey:      []byte("n"),
			}}
			if raw != nil {
				secret.Data[bootstrapTokenExpiresAtSecretKey] = raw
				secret.Data[bootNonceExpiresAtSecretKey] = raw
			}
			creds := readBootstrapCredentials(secret)
			Expect(creds.tokenValid(now)).To(BeFalse(), "token expiry %q", raw)
			Expect(creds.nonceValid(now)).To(BeFalse(), "nonce expiry %q", raw)
			Expect(verifyBootNonce("n", creds, now)).To(BeFalse(), "nonce expiry %q", raw)
		}
	})

	It("verifies only the Secret's own nonce, and only before its expiry", func() {
		now := time.Now()
		creds := bootstrapCredentials{nonce: "the-nonce", nonceExpiresAt: now.Add(time.Minute)}
		Expect(verifyBootNonce("the-nonce", creds, now)).To(BeTrue())
		Expect(verifyBootNonce("another-nonce", creds, now)).To(BeFalse())
		Expect(verifyBootNonce("", creds, now)).To(BeFalse())
		Expect(verifyBootNonce("the-nonce", creds, now.Add(time.Minute))).To(BeFalse(), "expired at equality")
	})

	Describe("the consume record's client (D-031)", func() {
		consumedAt := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
		record := func(clientHash string) *infrav1.BootstrapStatus {
			at := metav1.NewTime(consumedAt)
			return &infrav1.BootstrapStatus{
				BootNonceConsumedAt: &at, BootNonceConsumedHash: auth.Hash("the-nonce"),
				BootNonceConsumedClientHash: clientHash,
			}
		}

		It("identifies the client with a hash keyed by the nonce, so status reveals nothing about the address", func() {
			h := bootNonceClientHash("the-nonce", "192.0.2.10")
			Expect(h).To(HaveLen(64))
			Expect(h).NotTo(Equal(auth.Hash("192.0.2.10")), "an unkeyed hash of an IPv4 address is reversed by enumeration")
			Expect(bootNonceClientHash("another-nonce", "192.0.2.10")).NotTo(Equal(h))
			Expect(bootNonceClientHash("the-nonce", "192.0.2.20")).NotTo(Equal(h))
			Expect(bootNonceClientHash("the-nonce", "2001:db8:0:0::1")).To(Equal(bootNonceClientHash("the-nonce", "2001:db8::1")),
				"one address written two ways is one client")
		})

		It("re-serves only the consuming client, and only before two minutes have passed", func() {
			client := bootNonceClientHash("the-nonce", "192.0.2.10")
			bs := record(client)
			Expect(bootNonceRetryAllowed(bs, client, consumedAt)).To(BeTrue())
			Expect(bootNonceRetryAllowed(bs, client, consumedAt.Add(2*time.Minute-time.Second))).To(BeTrue())
			Expect(bootNonceRetryAllowed(bs, client, consumedAt.Add(2*time.Minute))).To(BeFalse(), "boundary: the window has closed")
			Expect(bootNonceRetryAllowed(bs, bootNonceClientHash("the-nonce", "192.0.2.20"), consumedAt)).To(BeFalse())
		})

		It("re-serves nobody from a record that names no client, or from no record", func() {
			Expect(bootNonceRetryAllowed(record(""), "", consumedAt)).To(BeFalse())
			Expect(bootNonceRetryAllowed(record(""), bootNonceClientHash("the-nonce", "192.0.2.10"), consumedAt)).To(BeFalse())
			Expect(bootNonceRetryAllowed(nil, bootNonceClientHash("the-nonce", "192.0.2.10"), consumedAt)).To(BeFalse())
		})
	})

	Describe("boundBootstrapCredentials", func() {
		const ns, hostName, machine = "bound-ns", "bound-host", "bound-machine"
		const hostUID = types.UID("bound-host-uid")
		claimed := func(consumer, consumerNamespace string) *infrav1.PhysicalHost {
			host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: hostName, Namespace: ns, UID: hostUID}}
			if consumer != "" {
				host.Spec.ConsumerRef = &corev1.ObjectReference{
					Kind: "Beskar7Machine", APIVersion: InfrastructureAPIVersion,
					Name: consumer, Namespace: consumerNamespace,
				}
			}
			return host
		}
		reader := func(objs ...client.Object) client.Reader {
			return fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(objs...).Build()
		}
		bound := func() map[string][]byte {
			return boundCredentialData(machine, "t", time.Hour, "n", time.Minute)
		}
		// ownedBy returns the host as another object of the same name: one
		// deleted and recreated, or recreated by clusterctl move.
		ownedBy := func(uid types.UID) *infrav1.PhysicalHost {
			host := claimed(machine, ns)
			host.UID = uid
			return host
		}
		secretFor := func(kind string) []client.Object {
			switch kind {
			case "bound":
				return []client.Object{credentialSecret(claimed(machine, ns), bound())}
			case "unbound":
				return []client.Object{credentialSecret(claimed(machine, ns), map[string][]byte{bootstrapTokenSecretKey: []byte("t")})}
			case "unowned":
				return []client.Object{unownedCredentialSecret(ns, hostName, bound())}
			case "controlled by another host of the name":
				return []client.Object{credentialSecret(ownedBy("uid-of-a-deleted-host"), bound())}
			case "owned, but not as its controller":
				secret := unownedCredentialSecret(ns, hostName, bound())
				Expect(controllerutil.SetOwnerReference(claimed(machine, ns), secret, k8sClient.Scheme())).To(Succeed())
				return []client.Object{secret}
			}
			return nil
		}

		It("returns the credentials and the consumer when the host's claim names the machine they are bound to", func() {
			creds, key, err := boundBootstrapCredentials(ctx, claimReader{Reader: reader(secretFor("bound")...)}, claimed(machine, ns))
			Expect(err).NotTo(HaveOccurred())
			Expect(key).To(Equal(types.NamespacedName{Namespace: ns, Name: machine}))
			Expect(creds.token).To(Equal("t"))
			Expect(creds.nonce).To(Equal("n"))
		})

		DescribeTable("refuses",
			func(consumer, consumerNamespace, secret string) {
				_, _, err := boundBootstrapCredentials(ctx, claimReader{Reader: reader(secretFor(secret)...)}, claimed(consumer, consumerNamespace))
				Expect(err).To(HaveOccurred())
			},
			Entry("a host nobody claims", "", "", "bound"),
			Entry("a claim naming another machine", "other-machine", ns, "bound"),
			Entry("a claim naming another namespace (SEC-12)", machine, "other-ns", "bound"),
			Entry("a host without a Secret", machine, ns, "none"),
			Entry("a Secret without a binding", machine, ns, "unbound"),
			// D-031: the name is deterministic, so anyone who can create a
			// Secret in the namespace can put one there before the manager does.
			Entry("a Secret no controller owns", machine, ns, "unowned"),
			Entry("a Secret controlled by an earlier host of the same name", machine, ns, "controlled by another host of the name"),
			Entry("a Secret that names the host as an owner but not as its controller", machine, ns, "owned, but not as its controller"),
		)

		It("accepts the Secret once clusterctl move has rewritten its owner to the moved host, and only then", func() {
			moved := ownedBy("uid-on-the-target-cluster")
			_, _, err := boundBootstrapCredentials(ctx, claimReader{Reader: reader(credentialSecret(moved, bound()))}, moved)
			Expect(err).NotTo(HaveOccurred(), "the mover rewrites ownerRef UIDs to the recreated owner's")

			_, _, err = boundBootstrapCredentials(ctx, claimReader{Reader: reader(credentialSecret(claimed(machine, ns), bound()))}, moved)
			Expect(err).To(HaveOccurred(), "an ownerRef still naming the source host's UID names another object")
		})

		It("refuses a host without a UID, whatever the Secret's owner says", func() {
			host := ownedBy("")
			_, _, err := boundBootstrapCredentials(ctx, claimReader{Reader: reader(credentialSecret(host, bound()))}, host)
			Expect(err).To(HaveOccurred())
		})
	})
})

// mirrorBootstrapCredentials copies the Secret's hashes and lifetimes into
// status for operators; nothing authenticates against the copy (D-029). Pure
// unit against a fake client.
var _ = Describe("mirrorBootstrapCredentials", func() {
	const ns, hostName = "mirror-ns", "mirror-host"
	var (
		now        time.Time
		consumedAt metav1.Time
	)
	BeforeEach(func() {
		now = time.Now().Truncate(time.Second)
		consumedAt = metav1.NewTime(now.Add(-time.Minute))
	})

	const (
		mirrorBase = "https://callback.example.com"
		derivedURL = mirrorBase + "/api/v1/bootstrap/mirror-ns/mirror-host"
	)
	mirrorWith := func(base string, ph *infrav1.PhysicalHost, objs ...client.Object) {
		r := &PhysicalHostReconciler{
			Client:           fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(objs...).Build(),
			Log:              ctrl.Log.WithName("mirror-test"),
			BootstrapURLBase: base,
		}
		r.mirrorBootstrapCredentials(ctx, r.Log, ph)
	}
	mirror := func(ph *infrav1.PhysicalHost, objs ...client.Object) {
		mirrorWith(mirrorBase, ph, objs...)
	}
	hostWithStatus := func() *infrav1.PhysicalHost {
		return &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: hostName, Namespace: ns},
			Status: infrav1.PhysicalHostStatus{Bootstrap: &infrav1.BootstrapStatus{
				URL:                   "https://older-callback.example.com/api/v1/bootstrap/mirror-ns/mirror-host",
				TokenHash:             auth.Hash("older-token"),
				BootNonceHash:         auth.Hash("older-nonce"),
				BootNonceConsumedAt:   &consumedAt,
				BootNonceConsumedHash: auth.Hash("older-nonce"),
			}},
		}
	}

	It("mirrors the bound Secret's hashes and lifetimes with the URL it derives, and leaves the consume record alone", func() {
		ph := hostWithStatus()
		data := boundCredentialData("mirror-machine", "token", time.Hour, "nonce", 10*time.Minute)
		data[bootstrapTokenIssuedAtSecretKey] = credentialTime(now)
		mirror(ph, credentialSecret(ph, data))

		bs := ph.Status.Bootstrap
		Expect(bs.TokenHash).To(Equal(auth.Hash("token")))
		Expect(bs.IssuedAt.Time).To(BeTemporally("==", now))
		Expect(bs.ExpiresAt.Time).To(BeTemporally("~", now.Add(time.Hour), 2*time.Second))
		Expect(bs.BootNonceHash).To(Equal(auth.Hash("nonce")))
		Expect(bs.BootNonceExpiresAt.Time).To(BeTemporally("~", now.Add(10*time.Minute), 2*time.Second))
		Expect(bs.URL).To(Equal(derivedURL), "derived from the reconciler's base, replacing the older base's URL")
		Expect(bs.BootNonceConsumedAt).To(Equal(&consumedAt), "the consume record is the /boot handler's (D-010)")
		Expect(bs.BootNonceConsumedHash).To(Equal(auth.Hash("older-nonce")))
	})

	It("publishes the URL with the hashes on a host that has no Status.Bootstrap yet", func() {
		ph := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: hostName, Namespace: ns}}
		mirror(ph, credentialSecret(ph, boundCredentialData("mirror-machine", "token", time.Hour, "nonce", 10*time.Minute)))
		Expect(ph.Status.Bootstrap).NotTo(BeNil())
		Expect(ph.Status.Bootstrap.TokenHash).To(Equal(auth.Hash("token")))
		Expect(ph.Status.Bootstrap.URL).To(Equal(derivedURL))
	})

	It("publishes no URL when the reconciler has no base, and leaves the one the status holds", func() {
		ph := hostWithStatus()
		older := ph.Status.Bootstrap.URL
		mirrorWith("", ph, credentialSecret(ph, boundCredentialData("mirror-machine", "token", time.Hour, "nonce", 10*time.Minute)))
		Expect(ph.Status.Bootstrap.TokenHash).To(Equal(auth.Hash("token")))
		Expect(ph.Status.Bootstrap.URL).To(Equal(older))
	})

	It("mirrors a missing or malformed expiry as absent, as the verifier reads it", func() {
		ph := hostWithStatus()
		data := boundCredentialData("mirror-machine", "token", time.Hour, "nonce", time.Minute)
		data[bootstrapTokenExpiresAtSecretKey] = []byte("next tuesday")
		delete(data, bootNonceExpiresAtSecretKey)
		mirror(ph, credentialSecret(ph, data))
		Expect(ph.Status.Bootstrap.TokenHash).To(Equal(auth.Hash("token")))
		Expect(ph.Status.Bootstrap.ExpiresAt).To(BeNil())
		Expect(ph.Status.Bootstrap.BootNonceExpiresAt).To(BeNil())
	})

	It("leaves status alone for a Secret written before the consumer binding, which authenticates nothing", func() {
		ph := hostWithStatus()
		before := ph.Status.DeepCopy()
		mirror(ph, credentialSecret(ph, map[string][]byte{bootstrapTokenSecretKey: []byte("token")}))
		Expect(ph.Status).To(Equal(*before))
	})

	It("clears the mirrored credentials when the Secret is gone, keeping the URL and the consume record", func() {
		ph := hostWithStatus()
		older := ph.Status.Bootstrap.URL
		mirror(ph)
		bs := ph.Status.Bootstrap
		Expect(bs.TokenHash).To(BeEmpty())
		Expect(bs.BootNonceHash).To(BeEmpty())
		Expect(bs.ExpiresAt).To(BeNil())
		Expect(bs.URL).To(Equal(older), "the URL names the host, not a claim, and is not cleared with the credentials")
		Expect(bs.BootNonceConsumedHash).To(Equal(auth.Hash("older-nonce")))
	})

	It("writes nothing on a host that has no Status.Bootstrap and no Secret", func() {
		ph := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: hostName, Namespace: ns}}
		mirror(ph)
		Expect(ph.Status.Bootstrap).To(BeNil())
	})
})

// PhysicalHost.Status.Bootstrap.URL used to be copied from an annotation. The
// Beskar7Machine controller computed the URL and left it in
// infrastructure.cluster.x-k8s.io/bootstrap-url, and the PhysicalHost reconciler
// copied whatever the annotation held, with no check on who wrote it: the one
// annotation the reconciler turned into status without a binding (D-034,
// D-037). The URL depends only on --bootstrap-url-base and the host's name, so
// the reconciler now derives it itself and the annotation is retired. These
// specs pin the three things that follow: the legitimate flow still publishes
// the URL, an annotation changes nothing, and the URL's timing and lifetime are
// the ones status.bootstrap always had.

var _ = Describe("PhysicalHost.Status.Bootstrap.URL is derived by the reconciler, not copied from an annotation", func() {
	const callbackBase = "https://callback.example.com:8082"

	var (
		ns       *corev1.Namespace
		hostR    *PhysicalHostReconciler
		machineR *Beskar7MachineReconciler
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "bootstrap-url-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		hostR = &PhysicalHostReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("bootstrap-url-host"),
			Recorder:             events.NewFakeRecorder(100),
			RedfishClientFactory: reachableBMC(),
			BootstrapURLBase:     callbackBase,
		}
		machineR = &Beskar7MachineReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("bootstrap-url-machine"),
			RedfishClientFactory: reachableBMC(),
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	expectedURL := func(key client.ObjectKey) string {
		return fmt.Sprintf("%s/api/v1/bootstrap/%s/%s", callbackBase, key.Namespace, key.Name)
	}

	// claimedUnminted creates a claimed InUse host whose machine has not minted
	// its credentials yet, and returns it with the machine, the host as it stands
	// before the machine's first pass.
	claimedUnminted := func(name string) (client.ObjectKey, *infrav1.Beskar7Machine) {
		machine, _ := consumerWithBootstrapData(ns.Name, name+"-machine", "BOOTSTRAP-URL-"+name)
		return provisioningHost(ns.Name, name, machine.Name, infrav1.StateInUse, nil), machine
	}

	// mint has the machine mint the host's credentials through triggerInspection,
	// as its first pass over a claimed host does.
	mint := func(key client.ObjectKey, machine *infrav1.Beskar7Machine) {
		_, err := machineR.triggerInspection(ctx, machineR.Log, machine, getPhysicalHost(key))
		Expect(err).NotTo(HaveOccurred())
	}

	It("publishes the URL together with the credentials' hashes once the machine has minted them, and not before", func() {
		key, machine := claimedUnminted("url-flow-host")

		By("a claimed host whose machine has minted nothing yet: no URL, no hashes")
		Expect(settlePhysicalHost(hostR, key).Status.Bootstrap).To(BeNil())

		By("the machine minting the credentials, and the host taking them up")
		mint(key, machine)
		host := settlePhysicalHost(hostR, key)

		Expect(host.Status.Bootstrap).NotTo(BeNil())
		Expect(host.Status.Bootstrap.URL).To(Equal(expectedURL(key)))
		Expect(host.Status.Bootstrap.TokenHash).To(Equal(auth.Hash(callbackTokenOf(key))),
			"the URL and the token hash appear in the same write, which is what cmd/mock-inspector waits for")
		Expect(host.Annotations).NotTo(HaveKey(BootstrapURLAnnotation), "nothing signals the URL through an annotation")
	})

	It("follows --bootstrap-url-base, whatever the trailing slash", func() {
		key, machine := claimedUnminted("url-base-host")
		mint(key, machine)
		Expect(settlePhysicalHost(hostR, key).Status.Bootstrap.URL).To(Equal(expectedURL(key)))

		hostR.BootstrapURLBase = "https://boot.example.net/"
		Expect(settlePhysicalHost(hostR, key).Status.Bootstrap.URL).To(
			Equal(fmt.Sprintf("https://boot.example.net/api/v1/bootstrap/%s/%s", key.Namespace, key.Name)))
	})

	It("keeps the URL when the host is released, as the status always did", func() {
		key, machine := claimedUnminted("url-release-host")
		mint(key, machine)
		Expect(settlePhysicalHost(hostR, key).Status.Bootstrap.URL).To(Equal(expectedURL(key)))

		releasePhysicalHost(key)
		released := settlePhysicalHost(hostR, key)
		Expect(released.Spec.ConsumerRef).To(BeNil())
		Expect(released.Status.Bootstrap).NotTo(BeNil())
		Expect(released.Status.Bootstrap.URL).To(Equal(expectedURL(key)))
	})

	DescribeTable("a hand-set bootstrap-url annotation changes nothing and is removed",
		func(setup func(key client.ObjectKey, machine *infrav1.Beskar7Machine) string) {
			key, machine := claimedUnminted("url-forged-host")
			want := setup(key, machine)

			annotateHost(key, BootstrapURLAnnotation, "https://attacker.example.com/api/v1/bootstrap/other/host")
			host := settlePhysicalHost(hostR, key)

			Expect(host.Annotations).NotTo(HaveKey(BootstrapURLAnnotation), "removed on sight")
			if want == "" {
				Expect(host.Status.Bootstrap).To(BeNil(), "an annotation is never promoted into status")
				return
			}
			Expect(host.Status.Bootstrap).NotTo(BeNil())
			Expect(host.Status.Bootstrap.URL).To(Equal(want), "the URL stays the one the reconciler derives")
		},
		Entry("on a claimed host before its machine has minted anything", func(client.ObjectKey, *infrav1.Beskar7Machine) string {
			return ""
		}),
		Entry("on a host that already shows its URL", func(key client.ObjectKey, machine *infrav1.Beskar7Machine) string {
			mint(key, machine)
			Expect(settlePhysicalHost(hostR, key).Status.Bootstrap.URL).To(Equal(expectedURL(key)))
			return expectedURL(key)
		}),
	)

	It("removes a stale annotation an older manager left, even one carrying the right value, and derives the URL itself", func() {
		key, machine := claimedUnminted("url-stale-host")
		mint(key, machine)
		annotateHost(key, BootstrapURLAnnotation, expectedURL(key))

		host := settlePhysicalHost(hostR, key)

		Expect(host.Annotations).NotTo(HaveKey(BootstrapURLAnnotation))
		Expect(host.Status.Bootstrap.URL).To(Equal(expectedURL(key)))
	})
})

// validateAndDefault tests — pure unit, no envtest needed.
var _ = Describe("PhysicalHostReconciler.validateAndDefault", func() {
	It("should fail when BootstrapURLBase is empty, so a host is never published without a URL", func() {
		r := &PhysicalHostReconciler{RedfishClientFactory: reachableBMC()}
		Expect(r.validateAndDefault()).To(MatchError(ContainSubstring("BootstrapURLBase is empty")))
	})

	It("should succeed when BootstrapURLBase and CleaningTimeout are set", func() {
		r := &PhysicalHostReconciler{
			RedfishClientFactory: reachableBMC(),
			BootstrapURLBase:     "https://example.com:8082",
			CleaningTimeout:      DefaultCleaningTimeout,
		}
		Expect(r.validateAndDefault()).To(Succeed())
	})

	DescribeTable("should fail on a cleaning timeout of zero or less instead of using the default",
		func(timeout time.Duration) {
			r := &PhysicalHostReconciler{
				RedfishClientFactory: reachableBMC(),
				BootstrapURLBase:     "https://example.com:8082",
				CleaningTimeout:      timeout,
			}
			Expect(r.validateAndDefault()).To(MatchError(ContainSubstring("must be above zero")))
		},
		Entry("zero", time.Duration(0)),
		Entry("negative", -time.Minute),
	)
})

var _ = Describe("bootstrapURL", func() {
	host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: "host-01", Namespace: "my-ns"}}

	It("is the same with and without a trailing slash on the base", func() {
		withSlash := bootstrapURL("https://beskar7-controller-manager.capb7-system.svc:8082/", host)
		withoutSlash := bootstrapURL("https://beskar7-controller-manager.capb7-system.svc:8082", host)
		Expect(withSlash).To(Equal(withoutSlash))
		Expect(withSlash).To(Equal("https://beskar7-controller-manager.capb7-system.svc:8082/api/v1/bootstrap/my-ns/host-01"))
	})

	It("names the route the callback server serves bootstrap data on", func() {
		Expect(bootstrapURL("https://mgr:8082", host)).To(Equal("https://mgr:8082/api/v1/bootstrap/my-ns/host-01"))
	})
})
