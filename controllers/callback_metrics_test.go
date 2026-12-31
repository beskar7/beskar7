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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

func metricValue(metric prometheus.Metric) float64 {
	GinkgoHelper()
	m := &dto.Metric{}
	Expect(metric.Write(m)).To(Succeed())
	if h := m.GetHistogram(); h != nil {
		return float64(h.GetSampleCount())
	}
	return m.GetCounter().GetValue()
}

func callbackRequests(route string, code int) float64 {
	GinkgoHelper()
	return metricValue(internalmetrics.CallbackRequestDuration.WithLabelValues(route, fmt.Sprint(code)).(prometheus.Metric))
}

func signalRejections(annotation, namespace string) float64 {
	GinkgoHelper()
	signal := strings.TrimPrefix(annotation, "infrastructure.cluster.x-k8s.io/")
	return metricValue(internalmetrics.CallbackSignalRejectionsTotal.WithLabelValues(signal, namespace))
}

// seriesOf returns the label values of every series of c, joined.
func seriesOf(c prometheus.Collector) []string {
	GinkgoHelper()
	ch := make(chan prometheus.Metric, 1000)
	c.Collect(ch)
	close(ch)
	var all []string
	for metric := range ch {
		m := &dto.Metric{}
		Expect(metric.Write(m)).To(Succeed())
		for _, l := range m.GetLabel() {
			all = append(all, l.GetValue())
		}
	}
	return all
}

var _ = Describe("Callback server metrics", func() {
	var (
		ns     *corev1.Namespace
		server *httptest.Server
		host   *infrav1.PhysicalHost
		token  string
		nonce  string
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "callback-metrics-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		host, _, token, nonce = bootTestFixture(ns.Name)
		server = newCallbackTestServer()
	})

	AfterEach(func() {
		server.Close()
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	bootstrapURL := func(hostName string) string {
		return fmt.Sprintf("%s/api/v1/bootstrap/%s/%s", server.URL, ns.Name, hostName)
	}
	get := func(url, bearer string) int {
		GinkgoHelper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		Expect(err).NotTo(HaveOccurred())
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		readBody(resp)
		return resp.StatusCode
	}
	editSecret := func(edit func(map[string][]byte)) {
		GinkgoHelper()
		rewriteCredentials(client.ObjectKeyFromObject(host), edit)
	}

	It("counts a request by its route and code, never by its path", func() {
		before := callbackRequests("inspection", http.StatusAccepted)
		code, _ := callbackRequest(http.MethodPost,
			fmt.Sprintf("%s/api/v1/inspection/%s/%s", server.URL, ns.Name, host.Name), token)
		Expect(code).To(Equal(http.StatusAccepted))
		Expect(callbackRequests("inspection", code) - before).To(Equal(1.0))

		notFound := callbackRequests("other", http.StatusNotFound)
		wrongMethod := callbackRequests("other", http.StatusMethodNotAllowed)
		Expect(get(server.URL+"/made-up/path", "")).To(Equal(http.StatusNotFound))
		Expect(get(fmt.Sprintf("%s/api/v1/inspection/%s/%s", server.URL, ns.Name, host.Name), "")).To(Equal(http.StatusMethodNotAllowed))
		Expect(callbackRequests("other", http.StatusNotFound) - notFound).To(Equal(1.0))
		Expect(callbackRequests("other", http.StatusMethodNotAllowed) - wrongMethod).To(Equal(1.0))

		Expect(get(bootstrapURL("made-up-host"), "made-up-token")).To(Equal(http.StatusUnauthorized))
		Expect(append(seriesOf(internalmetrics.CallbackRequestDuration), seriesOf(internalmetrics.CallbackAuthFailuresTotal)...)).
			NotTo(ContainElement(Or(ContainSubstring("made-up"), Equal(ns.Name), Equal(host.Name))))
	})

	It("does not count the health check", func() {
		mux := http.NewServeMux()
		mux.HandleFunc(callbackHealthPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		before := callbackRequests("other", http.StatusOK)
		instrumentCallbacks(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, callbackHealthPath, nil))
		Expect(callbackRequests("other", http.StatusOK)).To(Equal(before))
	})

	It("still closes the connection of a body over the limit", func() {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/v1/inspection/{namespace}/{hostName}", func(w http.ResponseWriter, r *http.Request) {
			if _, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8)); err != nil {
				http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			}
		})
		s := httptest.NewServer(instrumentCallbacks(mux))
		defer s.Close()
		resp, err := http.Post(s.URL+"/api/v1/inspection/a/b", "text/plain", bufio.NewReader(strings.NewReader("more than eight bytes")))
		Expect(err).NotTo(HaveOccurred())
		readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusRequestEntityTooLarge))
		Expect(resp.Close).To(BeTrue())
	})

	DescribeTable("counts a refused bearer token once, by reason",
		func(reason internalmetrics.CallbackAuthFailure, arrange func() (hostName, bearer string)) {
			hostName, bearer := arrange()
			count := func(r internalmetrics.CallbackAuthFailure) float64 {
				return metricValue(internalmetrics.CallbackAuthFailuresTotal.WithLabelValues("bootstrap", string(r)))
			}
			all := []internalmetrics.CallbackAuthFailure{
				internalmetrics.CallbackAuthMissingToken, internalmetrics.CallbackAuthUnknownHost,
				internalmetrics.CallbackAuthNoCredentials, internalmetrics.CallbackAuthExpired,
				internalmetrics.CallbackAuthMismatch, internalmetrics.CallbackAuthCanceled,
				internalmetrics.CallbackAuthError,
			}
			before := map[internalmetrics.CallbackAuthFailure]float64{}
			for _, r := range all {
				before[r] = count(r)
			}
			Expect(get(bootstrapURL(hostName), bearer)).To(Equal(http.StatusUnauthorized))
			for _, r := range all {
				want := 0.0
				if r == reason {
					want = 1
				}
				Expect(count(r)-before[r]).To(Equal(want), string(r))
			}
		},
		Entry("no token", internalmetrics.CallbackAuthMissingToken, func() (string, string) { return host.Name, "" }),
		Entry("no such host", internalmetrics.CallbackAuthUnknownHost, func() (string, string) { return "absent", token }),
		Entry("another token", internalmetrics.CallbackAuthMismatch, func() (string, string) { return host.Name, "not-the-token" }),
		Entry("an expired token", internalmetrics.CallbackAuthExpired, func() (string, string) {
			editSecret(func(d map[string][]byte) {
				d[bootstrapTokenExpiresAtSecretKey] = []byte(time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
			})
			return host.Name, token
		}),
		Entry("no credentials Secret", internalmetrics.CallbackAuthNoCredentials, func() (string, string) {
			Expect(k8sClient.Delete(ctx, getCredentialSecret(client.ObjectKeyFromObject(host)))).To(Succeed())
			return host.Name, token
		}),
	)

	unreadable := func(what client.Object) client.Client {
		base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		return interceptor.NewClient(base, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if fmt.Sprintf("%T", obj) == fmt.Sprintf("%T", what) {
					return errors.New("the API server is unavailable")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		})
	}

	// hangUp is a client during whose read of what, or whose patch if what is nil, the caller goes away.
	hangUp := func(what client.Object, cancel context.CancelFunc) client.Client {
		base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		return interceptor.NewClient(base, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if fmt.Sprintf("%T", obj) == fmt.Sprintf("%T", what) {
					cancel()
				}
				return c.Get(ctx, key, obj, opts...)
			},
			SubResourcePatch: func(ctx context.Context, c client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if what == nil {
					cancel()
				}
				return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
			},
		})
	}

	// refuseToken sends the host's token to a verifier that reads through c and expects code, counted once under want.
	refuseToken := func(reqCtx context.Context, c client.Client, code int, want internalmetrics.CallbackAuthFailure) {
		GinkgoHelper()
		log := ctrl.Log.WithName("callback-metrics")
		mux := http.NewServeMux()
		mux.Handle("GET /api/v1/bootstrap/{namespace}/{hostName}",
			auth.RequireBearer(log, newBearerTokenVerifier(claimReader{Reader: c}, log), &BootstrapHandler{Client: c, Log: log}))
		counter := internalmetrics.CallbackAuthFailuresTotal.WithLabelValues("bootstrap", string(want))
		before := metricValue(counter)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap/"+ns.Name+"/"+host.Name, nil).WithContext(reqCtx)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		instrumentCallbacks(mux).ServeHTTP(w, req)
		Expect(w.Code).To(Equal(code))
		Expect(metricValue(counter)-before).To(Equal(1.0), string(want))
	}

	DescribeTable("counts a token it cannot check as an error, not as a refusal", func(what client.Object) {
		refuseToken(ctx, unreadable(what), http.StatusServiceUnavailable, internalmetrics.CallbackAuthError)
	},
		Entry("the host", &infrav1.PhysicalHost{}),
		Entry("its credentials", &corev1.Secret{}),
	)

	DescribeTable("counts a client that hangs up during the check as canceled, not as an error", func(what client.Object) {
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		refuseToken(reqCtx, hangUp(what, cancel), http.StatusUnauthorized, internalmetrics.CallbackAuthCanceled)
	},
		Entry("the host", &infrav1.PhysicalHost{}),
		Entry("its credentials", &corev1.Secret{}),
	)

	It("counts a host outside the watched namespaces as unknown", func() {
		elsewhere := watchedHostClient{Client: unreadable(&infrav1.PhysicalHost{}), namespaces: []string{"elsewhere"}}
		refuseToken(ctx, elsewhere, http.StatusUnauthorized, internalmetrics.CallbackAuthUnknownHost)
	})

	Describe("/boot", func() {
		// bootWithin asks h for the script once and expects exactly one outcome to be counted.
		bootWithin := func(reqCtx context.Context, h *BootHandler, hostName, bootNonce string, code int, want internalmetrics.BootOutcome) {
			GinkgoHelper()
			mux := http.NewServeMux()
			mux.Handle("GET /api/v1/boot/{namespace}/{hostName}/{nonce}", h)
			total := func() (n float64) {
				ch := make(chan prometheus.Metric, 100)
				internalmetrics.BootRequestsTotal.Collect(ch)
				close(ch)
				for m := range ch {
					n += metricValue(m)
				}
				return n
			}
			outcome := internalmetrics.BootRequestsTotal.WithLabelValues(string(want))
			before, allBefore := metricValue(outcome), total()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
				"/api/v1/boot/"+ns.Name+"/"+hostName+"/"+url.PathEscape(bootNonce), nil).WithContext(reqCtx))
			Expect(w.Code).To(Equal(code))
			Expect(metricValue(outcome)-before).To(Equal(1.0), string(want))
			Expect(total() - allBefore).To(Equal(1.0))
		}
		boot := func(h *BootHandler, hostName, bootNonce string, code int, want internalmetrics.BootOutcome) {
			GinkgoHelper()
			bootWithin(ctx, h, hostName, bootNonce, code, want)
		}
		handler := func(c client.Client) *BootHandler {
			return &BootHandler{Client: c, Log: ctrl.Log.WithName("boot-metrics"), Config: bootTestConfig()}
		}

		It("tells the first fetch, a retry and a spent nonce apart", func() {
			h := handler(k8sClient)
			boot(h, host.Name, nonce, http.StatusOK, internalmetrics.BootOutcomeServed)
			boot(h, host.Name, nonce, http.StatusOK, internalmetrics.BootOutcomeServedAgain)

			fresh := getPhysicalHost(client.ObjectKeyFromObject(host))
			base := fresh.DeepCopy()
			long := metav1.NewTime(time.Now().Add(-2 * auth.BootNonceRetryWindow))
			fresh.Status.Bootstrap.BootNonceConsumedAt = &long
			Expect(k8sClient.Status().Patch(ctx, fresh, client.MergeFrom(base))).To(Succeed())
			boot(h, host.Name, nonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeNonceConsumed)
		})

		It("names why it refused a request", func() {
			refused := bootHandlerOpaqueFailureStatus
			boot(handler(k8sClient), "absent", nonce, refused, internalmetrics.BootOutcomeUnknownHost)
			boot(handler(k8sClient), host.Name, "not-the-nonce", refused, internalmetrics.BootOutcomeNonceMismatch)
			boot(handler(unreadable(&infrav1.PhysicalHost{})), host.Name, nonce, refused, internalmetrics.BootOutcomeError)
			boot(handler(unreadable(&corev1.Secret{})), host.Name, nonce, refused, internalmetrics.BootOutcomeError)

			setBootNonceExpiry(host.Name, ns.Name, []byte(time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)))
			boot(handler(k8sClient), host.Name, nonce, refused, internalmetrics.BootOutcomeNonceExpired)
			Expect(k8sClient.Delete(ctx, getCredentialSecret(client.ObjectKeyFromObject(host)))).To(Succeed())
			boot(handler(k8sClient), host.Name, nonce, refused, internalmetrics.BootOutcomeNoCredentials)
		})

		It("counts a script it cannot render", func() {
			h := handler(k8sClient)
			h.Config.CA = func() ([]byte, error) { return nil, errors.New("no CA") }
			boot(h, host.Name, nonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeRenderFailed)
		})

		It("counts a machine it cannot read as an error, not as a script it cannot render", func() {
			h := handler(unreadable(&infrav1.Beskar7Machine{}))
			boot(h, host.Name, nonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeError)
		})

		It("counts an owner Machine it cannot read as an error too", func() {
			ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "callback-metrics-generic-"}}
			Expect(k8sClient.Create(ctx, ns)).To(Succeed())
			generic, b7m, _, genericNonce := bootTestFixtureWithLayout(ns.Name, infrav1.TargetImageLayoutGeneric)
			h := handler(unreadable(&clusterv1.Machine{}))
			boot(h, generic.Name, genericNonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeRenderFailed)

			base := b7m.DeepCopy()
			b7m.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine", Name: "owner", UID: "owner-uid",
			}}
			Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(base))).To(Succeed())
			boot(h, generic.Name, genericNonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeError)
		})

		DescribeTable("counts a client that hangs up as canceled, not as an error", func(what client.Object) {
			reqCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			bootWithin(reqCtx, handler(hangUp(what, cancel)), host.Name, nonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeCanceled)
		},
			Entry("while the host is read", &infrav1.PhysicalHost{}),
			Entry("while its credentials are read", &corev1.Secret{}),
			Entry("while the nonce is consumed", nil),
			Entry("while the machine is read", &infrav1.Beskar7Machine{}),
		)

		It("counts a host outside the watched namespaces as unknown", func() {
			elsewhere := watchedHostClient{Client: unreadable(&infrav1.PhysicalHost{}), namespaces: []string{"elsewhere"}}
			boot(handler(elsewhere), host.Name, nonce, bootHandlerOpaqueFailureStatus, internalmetrics.BootOutcomeUnknownHost)
			here := watchedHostClient{Client: k8sClient, namespaces: []string{"elsewhere", ns.Name}}
			boot(handler(here), host.Name, nonce, http.StatusOK, internalmetrics.BootOutcomeServed)
		})

		It("counts a client over its rate limit", func() {
			h := handler(k8sClient)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for h.allowIP(h.clientIP(req)) {
			}
			boot(h, host.Name, nonce, http.StatusTooManyRequests, internalmetrics.BootOutcomeRateLimited)
		})
	})
})
