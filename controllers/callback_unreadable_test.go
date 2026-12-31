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
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

// faultyReader fails reads of one kind of object while err is set.
type faultyReader struct {
	kind client.Object
	err  error
}

func (f *faultyReader) client() client.Client {
	GinkgoHelper()
	base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
	Expect(err).NotTo(HaveOccurred())

	return interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if f.err != nil && fmt.Sprintf("%T", obj) == fmt.Sprintf("%T", f.kind) {
				return f.err
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
}

var _ = Describe("A callback whose token cannot be checked", func() {
	const (
		claimedHost  = "unread-host"
		claimMachine = "unread-machine"
		cleaningHost = "unread-cleaning-host"
	)

	var (
		ns     string
		reads  *faultyReader
		server *httptest.Server
		token  string
	)
	unavailable := apierrors.NewServiceUnavailable("api server unavailable")

	BeforeEach(func() {
		testNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "callback-unreadable-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
		})
		ns = testNs.Name

		log := ctrl.Log.WithName("callback-unreadable")
		machine, _ := consumerWithBootstrapData(ns, claimMachine, "UNREADABLE")
		key := provisioningHost(ns, claimedHost, claimMachine, infrav1.StateInspecting, nil)
		r := &Beskar7MachineReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  log,
			RedfishClientFactory: reachableBMC(),
		}
		token = ensureCredentials(r, machine, getPhysicalHost(key), time.Now()).token

		cleaning := claimedPhysicalHost(ns, cleaningHost, claimMachine)
		cleaning.Spec.ConsumerRef = nil
		Expect(k8sClient.Create(ctx, cleaning)).To(Succeed())
		cleaning.Status.State = infrav1.StateCleaning
		Expect(k8sClient.Status().Update(ctx, cleaning)).To(Succeed())

		reads = &faultyReader{}
		c := reads.client()
		claims := claimReader{Reader: c}
		accepted := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
		})
		mux := http.NewServeMux()
		handle := func(route string, verifier auth.Verifier, handler http.Handler) {
			mux.Handle("/api/v1/"+route+"/{namespace}/{hostName}", auth.RequireBearer(log, verifier, handler))
		}
		handle("inspection", newInspectionTokenVerifier(claims, log), &InspectionHandler{Client: c, Log: log})
		handle("bootstrap", newRunTokenVerifier(claims, log), accepted)
		handle("network-data", newRunTokenVerifier(claims, log), accepted)
		handle("provisioned", newBearerTokenVerifier(claims, log), accepted)
		handle("provision-failed", newBearerTokenVerifier(claims, log), accepted)
		handle("cleaned", newCleaningTokenVerifier(c, log), accepted)
		handle("clean-failed", newCleaningTokenVerifier(c, log), accepted)
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	call := func(route, host string) int {
		GinkgoHelper()
		code, _ := callbackRequest(http.MethodPost, server.URL+"/api/v1/"+route+"/"+ns+"/"+host, token)

		return code
	}
	hostOf := map[string]string{
		"inspection":       claimedHost,
		"bootstrap":        claimedHost,
		"network-data":     claimedHost,
		"provisioned":      claimedHost,
		"provision-failed": claimedHost,
		"cleaned":          cleaningHost,
		"clean-failed":     cleaningHost,
	}

	DescribeTable("gets 503 on every bearer route", func(kind client.Object) {
		reads.kind, reads.err = kind, unavailable
		for route, host := range hostOf {
			Expect(call(route, host)).To(Equal(http.StatusServiceUnavailable), route)
		}
	},
		Entry("while the PhysicalHost can't be read", &infrav1.PhysicalHost{}),
		Entry("while the token Secret can't be read", &corev1.Secret{}),
	)

	It("is accepted once reads work again", func() {
		reads.kind, reads.err = &corev1.Secret{}, unavailable
		Expect(call("inspection", claimedHost)).To(Equal(http.StatusServiceUnavailable))

		reads.err = nil
		Expect(call("inspection", claimedHost)).To(Equal(http.StatusAccepted))
	})

	It("still gets 401 for a missing host and a missing Secret", func() {
		Expect(call("inspection", "absent")).To(Equal(http.StatusUnauthorized))

		secret := getCredentialSecret(client.ObjectKey{Namespace: ns, Name: claimedHost})
		Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
		Expect(call("inspection", claimedHost)).To(Equal(http.StatusUnauthorized))
	})

	DescribeTable("still gets 401 when RBAC forbids the read", func(kind client.Object) {
		reads.kind = kind
		reads.err = apierrors.NewForbidden(schema.GroupResource{Resource: "objects"}, claimedHost, errors.New("no access"))
		Expect(call("inspection", claimedHost)).To(Equal(http.StatusUnauthorized))
	},
		Entry("of the PhysicalHost", &infrav1.PhysicalHost{}),
		Entry("of the token Secret", &corev1.Secret{}),
	)

	It("is told apart from a refusal before the manager's cache starts", func() {
		unstarted, err := cache.New(cfg, cache.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())

		verify := newRunTokenVerifier(claimReader{Reader: unstarted}, ctrl.Log)
		Expect(verify(token, callbackPathRequest(ns, claimedHost))).To(MatchError(auth.ErrUnavailable))
	})
})

// callbackPathRequest is a request whose path names a host, as the mux leaves it for a verifier.
func callbackPathRequest(namespace, hostName string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetPathValue("namespace", namespace)
	req.SetPathValue("hostName", hostName)

	return req
}

func TestVerifierPoolClaimUnreadableIsUnavailable(t *testing.T) {
	for _, kind := range []client.Object{&infrav1.PhysicalHostPool{}, &corev1.Namespace{}, &infrav1.Beskar7Machine{}} {
		t.Run(fmt.Sprintf("%T", kind), func(t *testing.T) {
			host := claimedThrough(testPoolHost(poolTestHost, poolTestHostNamespace, poolTestPool),
				poolTestTenantNamespace, poolTestMachine, poolTestPool)
			objs := append(poolTestNamespaces(),
				testPool(poolTestPool, ""),
				testPoolMachine(poolTestMachine, poolTestTenantNamespace, poolTestPool),
				host)
			failing := failGetOf(newPoolTestClient(t, objs...), kind)

			verify := newRunTokenVerifier(claimReader{Reader: failing, hostPools: true}, ctrl.Log)
			err := verify("any-token", callbackPathRequest(poolTestHostNamespace, poolTestHost))
			if !errors.Is(err, auth.ErrUnavailable) {
				t.Fatalf("err = %v, want auth.ErrUnavailable", err)
			}
		})
	}
}
