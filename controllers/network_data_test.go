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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	networkDataTestNamespace = "netdata"
	networkDataTestHost      = "paris"
	networkDataTestSecret    = "paris-net"

	networkDataTestConsumerUID = types.UID("uid-machine-b")
	networkDataTestOldUID      = "uid-machine-a"
)

var networkDataTestBytes = []byte("network:\n  version: 2\n")

func networkDataTestHostWithRef(ref string) *infrav1.PhysicalHost {
	return &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: networkDataTestNamespace, Name: networkDataTestHost},
		Spec:       infrav1.PhysicalHostSpec{NetworkDataSecretRef: ref},
	}
}

func networkDataTestSecretFor(annotatedHost string, data []byte) *corev1.Secret {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: networkDataTestNamespace, Name: networkDataTestSecret},
		Data:       map[string][]byte{networkDataSecretKey: data},
	}
	if annotatedHost != "" {
		secret.Annotations = map[string]string{NetworkDataHostAnnotation: annotatedHost}
	}
	return secret
}

func TestLoadNetworkData(t *testing.T) {
	tests := []struct {
		name       string
		ref        string
		secret     *corev1.Secret
		wantData   []byte
		wantReason string
	}{
		{name: "no ref", ref: ""},
		{name: "served", ref: networkDataTestSecret, secret: networkDataTestSecretFor(networkDataTestHost, networkDataTestBytes), wantData: networkDataTestBytes},
		{name: "missing Secret", ref: networkDataTestSecret, wantReason: infrav1.NetworkDataSecretNotFoundReason},
		{name: "no annotation", ref: networkDataTestSecret, secret: networkDataTestSecretFor("", networkDataTestBytes), wantReason: infrav1.NetworkDataNotAuthorizedReason},
		{name: "annotation names another host", ref: networkDataTestSecret, secret: networkDataTestSecretFor("milan", networkDataTestBytes), wantReason: infrav1.NetworkDataNotAuthorizedReason},
		{name: "empty value", ref: networkDataTestSecret, secret: networkDataTestSecretFor(networkDataTestHost, nil), wantReason: infrav1.NetworkDataInvalidReason},
		{name: "over the cap", ref: networkDataTestSecret, secret: networkDataTestSecretFor(networkDataTestHost, bytes.Repeat([]byte("a"), maxNetworkDataSize+1)), wantReason: infrav1.NetworkDataInvalidReason},
		{name: "at the cap", ref: networkDataTestSecret, secret: networkDataTestSecretFor(networkDataTestHost, bytes.Repeat([]byte("a"), maxNetworkDataSize)), wantData: bytes.Repeat([]byte("a"), maxNetworkDataSize)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objects []client.Object
			if tt.secret != nil {
				objects = append(objects, tt.secret)
			}
			c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(objects...).Build()

			data, err := loadNetworkData(context.Background(), c, networkDataTestHostWithRef(tt.ref))

			if got := networkDataReason(err); got != tt.wantReason {
				t.Fatalf("reason = %q, want %q (err: %v)", got, tt.wantReason, err)
			}
			if tt.wantReason == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !bytes.Equal(data, tt.wantData) {
				t.Fatalf("data = %q, want %q", data, tt.wantData)
			}
		})
	}
}

func networkDataTestSecretForConsumer(consumer string) *corev1.Secret {
	secret := networkDataTestSecretFor(networkDataTestHost, networkDataTestBytes)
	secret.Annotations[NetworkDataConsumerAnnotation] = consumer
	return secret
}

func networkDataTestClaimedHost() *infrav1.PhysicalHost {
	host := networkDataTestHostWithRef(networkDataTestSecret)
	host.Spec.ConsumerRef = &corev1.ObjectReference{UID: networkDataTestConsumerUID}
	return host
}

func TestLoadNetworkDataConsumer(t *testing.T) {
	tests := []struct {
		name       string
		host       *infrav1.PhysicalHost
		secret     *corev1.Secret
		wantReason string
	}{
		{name: "claimed, no consumer annotation", host: networkDataTestClaimedHost(), secret: networkDataTestSecretFor(networkDataTestHost, networkDataTestBytes)},
		{name: "claimed, consumer matches", host: networkDataTestClaimedHost(), secret: networkDataTestSecretForConsumer(string(networkDataTestConsumerUID))},
		{name: "claimed, consumer is the previous claim", host: networkDataTestClaimedHost(), secret: networkDataTestSecretForConsumer(networkDataTestOldUID), wantReason: infrav1.NetworkDataStaleReason},
		{name: "claimed, consumer annotation empty", host: networkDataTestClaimedHost(), secret: networkDataTestSecretForConsumer(""), wantReason: infrav1.NetworkDataStaleReason},
		{name: "unclaimed, consumer is the previous claim", host: networkDataTestHostWithRef(networkDataTestSecret), secret: networkDataTestSecretForConsumer(networkDataTestOldUID)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(tt.secret).Build()

			data, err := loadNetworkData(context.Background(), c, tt.host)

			if got := networkDataReason(err); got != tt.wantReason {
				t.Fatalf("reason = %q, want %q (err: %v)", got, tt.wantReason, err)
			}
			if tt.wantReason != "" {
				if data != nil {
					t.Fatalf("data = %q, want none", data)
				}
				return
			}
			if err != nil || !bytes.Equal(data, networkDataTestBytes) {
				t.Fatalf("data = %q, err = %v, want %q", data, err, networkDataTestBytes)
			}
		})
	}
}

func TestReconcileNetworkDataCondition(t *testing.T) {
	tests := []struct {
		name       string
		ref        string
		secret     *corev1.Secret
		wantStatus metav1.ConditionStatus
		wantReason string
	}{
		{name: "no ref removes the condition", ref: ""},
		{name: "served", ref: networkDataTestSecret, secret: networkDataTestSecretFor(networkDataTestHost, networkDataTestBytes), wantStatus: metav1.ConditionTrue, wantReason: infrav1.NetworkDataAvailableReason},
		{name: "missing Secret", ref: networkDataTestSecret, wantStatus: metav1.ConditionFalse, wantReason: infrav1.NetworkDataSecretNotFoundReason},
		{name: "not opted in", ref: networkDataTestSecret, secret: networkDataTestSecretFor("milan", networkDataTestBytes), wantStatus: metav1.ConditionFalse, wantReason: infrav1.NetworkDataNotAuthorizedReason},
		{name: "invalid", ref: networkDataTestSecret, secret: networkDataTestSecretFor(networkDataTestHost, nil), wantStatus: metav1.ConditionFalse, wantReason: infrav1.NetworkDataInvalidReason},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objects []client.Object
			if tt.secret != nil {
				objects = append(objects, tt.secret)
			}
			c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(objects...).Build()
			r := &PhysicalHostReconciler{Client: c}
			host := networkDataTestHostWithRef(tt.ref)
			// A stale condition from an earlier ref must not survive.
			setTrue(host, infrav1.NetworkDataReadyCondition, infrav1.NetworkDataAvailableReason)

			r.reconcileNetworkData(context.Background(), logr.Discard(), host)

			cond := conditions.Get(host, infrav1.NetworkDataReadyCondition)
			if tt.wantReason == "" {
				if cond != nil {
					t.Fatalf("condition = %+v, want none", cond)
				}
				return
			}
			if cond == nil {
				t.Fatal("condition missing")
			}
			if cond.Status != tt.wantStatus || cond.Reason != tt.wantReason {
				t.Fatalf("condition = %s/%s, want %s/%s", cond.Status, cond.Reason, tt.wantStatus, tt.wantReason)
			}
		})
	}
}

func TestSecretToPhysicalHostsMapsNetworkDataSecret(t *testing.T) {
	host := networkDataTestHostWithRef(networkDataTestSecret)
	other := networkDataTestHostWithRef("")
	other.Name = "milan"
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, other).Build()
	r := &PhysicalHostReconciler{Client: c}

	got := r.SecretToPhysicalHosts(context.Background(), networkDataTestSecretFor(networkDataTestHost, networkDataTestBytes))

	if len(got) != 1 || got[0].Name != networkDataTestHost || got[0].Namespace != networkDataTestNamespace {
		t.Fatalf("requests = %v, want only %s/%s", got, networkDataTestNamespace, networkDataTestHost)
	}
}

const networkDataWaitGeneration = 3

// networkDataWaitHost is a claimed host with a network data ref and, when
// status is set, a NetworkDataReady condition observed at observedGeneration.
func networkDataWaitHost(status metav1.ConditionStatus, observedGeneration int64) *infrav1.PhysicalHost {
	host := networkDataTestHostWithRef(networkDataTestSecret)
	host.Generation = networkDataWaitGeneration
	host.Status.State = infrav1.StateInUse
	if status == "" {
		return host
	}
	host.Status.Conditions = []metav1.Condition{{
		Type:               infrav1.NetworkDataReadyCondition,
		Status:             status,
		Reason:             infrav1.NetworkDataNotAuthorizedReason,
		ObservedGeneration: observedGeneration,
	}}
	return host
}

func TestHostWaitingForNetworkData(t *testing.T) {
	tests := []struct {
		name string
		host *infrav1.PhysicalHost
		want bool
	}{
		{name: "no ref", host: networkDataTestHostWithRef(""), want: false},
		{name: "ref, not checked yet", host: networkDataWaitHost("", 0), want: true},
		{name: "ref, refused", host: networkDataWaitHost(metav1.ConditionFalse, networkDataWaitGeneration), want: true},
		{name: "ref, ready", host: networkDataWaitHost(metav1.ConditionTrue, networkDataWaitGeneration), want: false},
		{name: "ref, ready for an older spec", host: networkDataWaitHost(metav1.ConditionTrue, networkDataWaitGeneration-1), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hostWaitingForNetworkData(tt.host); got != tt.want {
				t.Fatalf("hostWaitingForNetworkData = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestHandlePhysicalHostStateWaitsForNetworkData proves a claimed host whose
// network data cannot be served is not booted. The reconciler has no Redfish
// client factory, so reaching triggerInspection would fail the call.
func TestHandlePhysicalHostStateWaitsForNetworkData(t *testing.T) {
	r := &Beskar7MachineReconciler{Log: logr.Discard()}
	machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Namespace: networkDataTestNamespace, Name: "b7m"}}
	host := networkDataWaitHost(metav1.ConditionFalse, networkDataWaitGeneration)

	result, err := r.handlePhysicalHostState(context.Background(), logr.Discard(), machine, host)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != (ctrl.Result{RequeueAfter: 30 * time.Second}) {
		t.Fatalf("result = %+v, want a 30s requeue", result)
	}
	cond := conditions.Get(machine, infrav1.InfrastructureReadyCondition)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != infrav1.WaitingForNetworkDataReason {
		t.Fatalf("InfrastructureReady = %+v, want False/%s", cond, infrav1.WaitingForNetworkDataReason)
	}
	if machine.Status.Phase != nil && *machine.Status.Phase == infrav1.PhaseFailed {
		t.Fatal("the machine failed; it must wait")
	}
}

const networkDataRoute = "GET /api/v1/network-data/{namespace}/{hostName}"

// buildNetworkDataMux wires the network data handler as SetupCallbackServer does.
func buildNetworkDataMux() *http.ServeMux {
	log := ctrl.Log.WithName("network-data-handler-test")
	handler := &NetworkDataHandler{Client: k8sClient, Log: log}
	mux := http.NewServeMux()
	mux.Handle(networkDataRoute, auth.RequireBearer(log, newRunTokenVerifier(claimReader{Reader: k8sClient}, log), handler))
	return mux
}

var _ = Describe("Network data GET handler (v4.3)", func() {
	const (
		hostName    = "networkdata-host"
		machineName = "networkdata-b7m"
		secretName  = "networkdata-secret"
	)

	var (
		testNs       *corev1.Namespace
		physicalHost *infrav1.PhysicalHost
		server       *httptest.Server
		token        string
		b7machineUID types.UID
		payload      = []byte("network:\n  version: 2\n  ethernets:\n    boot:\n      dhcp4: true\n")
	)

	setRef := func(ref string) {
		ph := getPhysicalHost(client.ObjectKeyFromObject(physicalHost))
		base := ph.DeepCopy()
		ph.Spec.NetworkDataSecretRef = ref
		Expect(k8sClient.Patch(ctx, ph, client.MergeFrom(base))).To(Succeed())
	}

	putNetworkDataSecret := func(annotatedHost string, data []byte) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: testNs.Name},
			Data:       map[string][]byte{networkDataSecretKey: data},
		}
		if annotatedHost != "" {
			secret.Annotations = map[string]string{NetworkDataHostAnnotation: annotatedHost}
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
	}

	get := func(bearer string) *http.Response {
		req, err := http.NewRequest(http.MethodGet,
			fmt.Sprintf("%s/api/v1/network-data/%s/%s", server.URL, testNs.Name, hostName), bytes.NewReader(nil))
		Expect(err).NotTo(HaveOccurred())
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		return resp
	}

	expectStatus := func(bearer string, status int) {
		resp := get(bearer)
		defer func() { _ = resp.Body.Close() }()
		Expect(resp.StatusCode).To(Equal(status))
	}

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "network-data-handler-test-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

		physicalHost = &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: hostName, Namespace: testNs.Name},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.77.11",
					CredentialsSecretRef: "irrelevant",
				},
			},
		}
		Expect(k8sClient.Create(ctx, physicalHost)).To(Succeed())

		b7machine := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: testNs.Name},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot-server/inspect.ipxe",
				TargetImageURL:     "http://boot-server/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}
		Expect(k8sClient.Create(ctx, b7machine)).To(Succeed())
		b7machineUID = b7machine.UID

		hostKey := client.ObjectKeyFromObject(physicalHost)
		setHostConsumer(hostKey, machineName)
		var err error
		token, _, err = auth.MintToken()
		Expect(err).NotTo(HaveOccurred())
		putCredentialSecret(hostKey, boundCredentialData(machineName, token, 30*time.Minute, "", 0))

		server = httptest.NewServer(buildNetworkDataMux())
	})

	AfterEach(func() {
		server.Close()
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	It("rejects a request without a bearer token (401)", func() {
		setRef(secretName)
		putNetworkDataSecret(hostName, payload)
		expectStatus("", http.StatusUnauthorized)
	})

	It("rejects a token that is not the host's (401)", func() {
		setRef(secretName)
		putNetworkDataSecret(hostName, payload)
		other, _, err := auth.MintToken()
		Expect(err).NotTo(HaveOccurred())
		expectStatus(other, http.StatusUnauthorized)
	})

	It("answers 404 when the host has no network data", func() {
		expectStatus(token, http.StatusNotFound)
	})

	It("serves the Secret bytes verbatim, uncached (200)", func() {
		setRef(secretName)
		putNetworkDataSecret(hostName, payload)

		resp := get(token)
		defer func() { _ = resp.Body.Close() }()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		Expect(resp.Header.Get(headerContentType)).To(Equal(contentTypeOctetStream))
		Expect(resp.Header.Get(headerCacheControl)).To(Equal(cacheControlNoStore))
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(body).To(Equal(payload))
	})

	It("refuses a Secret that does not name the host (409)", func() {
		setRef(secretName)
		putNetworkDataSecret("another-host", payload)
		expectStatus(token, http.StatusConflict)
	})

	It("refuses a Secret without the opt-in annotation (409)", func() {
		setRef(secretName)
		putNetworkDataSecret("", payload)
		expectStatus(token, http.StatusConflict)
	})

	It("refuses a Secret rendered for another consumer (409)", func() {
		setRef(secretName)
		putNetworkDataSecret(hostName, payload)
		ph := getPhysicalHost(client.ObjectKeyFromObject(physicalHost))
		base := ph.DeepCopy()
		ph.Spec.ConsumerRef.UID = b7machineUID
		Expect(k8sClient.Patch(ctx, ph, client.MergeFrom(base))).To(Succeed())
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: testNs.Name, Name: secretName}, secret)).To(Succeed())
		secretBase := secret.DeepCopy()
		secret.Annotations[NetworkDataConsumerAnnotation] = "previous-claim-uid"
		Expect(k8sClient.Patch(ctx, secret, client.MergeFrom(secretBase))).To(Succeed())
		expectStatus(token, http.StatusConflict)
	})

	It("refuses a missing Secret (409)", func() {
		setRef(secretName)
		expectStatus(token, http.StatusConflict)
	})

	It("refuses an oversize value (409)", func() {
		setRef(secretName)
		putNetworkDataSecret(hostName, bytes.Repeat([]byte("a"), maxNetworkDataSize+1))
		expectStatus(token, http.StatusConflict)
	})

	It("serves nothing once the host is released (401)", func() {
		setRef(secretName)
		putNetworkDataSecret(hostName, payload)
		ph := getPhysicalHost(client.ObjectKeyFromObject(physicalHost))
		base := ph.DeepCopy()
		ph.Spec.ConsumerRef = nil
		Expect(k8sClient.Patch(ctx, ph, client.MergeFrom(base))).To(Succeed())
		expectStatus(token, http.StatusUnauthorized)
	})
})

const (
	networkDataStatusMachine = "b7m-01"
	networkDataStatusToken   = "status-token-0123456789abcdef"
)

// networkDataStatusCase is one state of the host, its credentials and its
// network data Secret, and the status the handler must answer for it.
type networkDataStatusCase struct {
	name string
	// claimedBy is the machine the host's claim names; the credentials are
	// always bound to networkDataStatusMachine.
	claimedBy string
	noHost    bool
	secret    *corev1.Secret
	// noMachine leaves the machine the credentials are bound to out.
	noMachine bool
	// phase is that machine's status.phase.
	phase string
	// failGet makes a Get of an object of this type fail with an API error.
	failGet client.Object
	// liveSecret, when set, is the network data Secret as the API server has
	// it, while the cached client still holds secret.
	liveSecret *corev1.Secret
	want       int
}

// serveNetworkDataStatus calls NetworkDataHandler past the bearer middleware,
// so the handler's own checks decide the answer.
func serveNetworkDataStatus(t *testing.T, tc networkDataStatusCase) int {
	t.Helper()
	scheme := newSchemeForTest(t)
	host := networkDataTestHostWithRef(networkDataTestSecret)
	host.UID = types.UID("status-host-uid")
	host.Spec.ConsumerRef = &corev1.ObjectReference{
		Kind: "Beskar7Machine", APIVersion: InfrastructureAPIVersion,
		Name: tc.claimedBy, Namespace: networkDataTestNamespace,
	}
	credentials := unownedCredentialSecret(networkDataTestNamespace, networkDataTestHost,
		boundCredentialData(networkDataStatusMachine, networkDataStatusToken, time.Hour, "", 0))
	if err := controllerutil.SetControllerReference(host, credentials, scheme); err != nil {
		t.Fatalf("own credentials Secret: %v", err)
	}
	objects := []client.Object{credentials}
	if !tc.noHost {
		objects = append(objects, host)
	}
	if !tc.noMachine {
		objects = append(objects, &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Namespace: networkDataTestNamespace, Name: networkDataStatusMachine},
			Status:     infrav1.Beskar7MachineStatus{Phase: ptr.To(tc.phase)},
		})
	}
	if tc.secret != nil {
		objects = append(objects, tc.secret)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if tc.failGet != nil && key.Name == tc.failGet.GetName() && sameKind(obj, tc.failGet) {
					return apierrors.NewInternalError(errors.New("the API server is struggling"))
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/network-data/"+networkDataTestNamespace+"/"+networkDataTestHost, nil)
	req.Header.Set("Authorization", "Bearer "+networkDataStatusToken)
	req.SetPathValue("namespace", networkDataTestNamespace)
	req.SetPathValue("hostName", networkDataTestHost)
	handler := &NetworkDataHandler{Client: c, Log: logr.Discard()}
	if tc.liveSecret != nil {
		handler.APIReader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.liveSecret).Build()
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w.Code
}

func sameKind(a, b client.Object) bool {
	switch b.(type) {
	case *infrav1.PhysicalHost:
		_, ok := a.(*infrav1.PhysicalHost)
		return ok
	case *infrav1.Beskar7Machine:
		_, ok := a.(*infrav1.Beskar7Machine)
		return ok
	case *corev1.Secret:
		_, ok := a.(*corev1.Secret)
		return ok
	}
	return false
}

// TestNetworkDataHandlerStatus pins what the inspector does with each answer:
// 404 installs without the file, so it is only "no ref"; a refusal is 401 and
// a failed read is 500, which the inspector retries.
func TestNetworkDataHandlerStatus(t *testing.T) {
	served := networkDataTestSecretFor(networkDataTestHost, networkDataTestBytes)
	noKey := networkDataTestSecretFor(networkDataTestHost, nil)
	noKey.Data = nil
	optedOut := networkDataTestSecretFor("", networkDataTestBytes)

	tests := []networkDataStatusCase{
		{name: "served", claimedBy: networkDataStatusMachine, secret: served, want: http.StatusOK},
		{name: "claim moved to another machine", claimedBy: "b7m-02", secret: served, want: http.StatusUnauthorized},
		{name: "host gone", claimedBy: networkDataStatusMachine, noHost: true, secret: served, want: http.StatusUnauthorized},
		{name: "machine gone", claimedBy: networkDataStatusMachine, noMachine: true, secret: served, want: http.StatusUnauthorized},
		{name: "machine failed", claimedBy: networkDataStatusMachine, phase: infrav1.PhaseFailed, secret: served, want: http.StatusUnauthorized},
		{name: "machine read fails", claimedBy: networkDataStatusMachine, secret: served,
			failGet: &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Name: networkDataStatusMachine}}, want: http.StatusInternalServerError},
		{name: "host read fails", claimedBy: networkDataStatusMachine, secret: served,
			failGet: &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: networkDataTestHost}}, want: http.StatusInternalServerError},
		{name: "credentials read fails", claimedBy: networkDataStatusMachine, secret: served,
			failGet: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: bootstrapTokenSecretName(networkDataTestHost)}}, want: http.StatusInternalServerError},
		{name: "network data read fails", claimedBy: networkDataStatusMachine, secret: served,
			failGet: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: networkDataTestSecret}}, want: http.StatusInternalServerError},
		{name: "no networkData key", claimedBy: networkDataStatusMachine, secret: noKey, want: http.StatusConflict},
		{name: "opt-in removed, cache not caught up", claimedBy: networkDataStatusMachine, secret: served, liveSecret: optedOut, want: http.StatusConflict},
		{name: "opted in, cache not caught up", claimedBy: networkDataStatusMachine, secret: optedOut, liveSecret: served, want: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serveNetworkDataStatus(t, tt); got != tt.want {
				t.Fatalf("status = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestClaimSkipsHostWithoutNetworkData proves a machine never claims a host
// whose network data cannot be served, and takes a usable host instead.
func TestClaimSkipsHostWithoutNetworkData(t *testing.T) {
	refused := func(name string) *infrav1.PhysicalHost {
		h := networkDataWaitHost(metav1.ConditionFalse, networkDataWaitGeneration)
		h.Name = name
		h.Status.State = infrav1.StateAvailable
		return h
	}
	usable := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: networkDataTestNamespace, Name: "usable"},
		Status:     infrav1.PhysicalHostStatus{State: infrav1.StateAvailable},
	}

	tests := []struct {
		name      string
		hosts     []client.Object
		wantClaim string
	}{
		{name: "only a refused host", hosts: []client.Object{refused("refused")}},
		{name: "a refused and a usable host", hosts: []client.Object{refused("a-refused"), usable.DeepCopy()}, wantClaim: "usable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := newSchemeForTest(t)
			machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Namespace: networkDataTestNamespace, Name: networkDataStatusMachine}}
			c := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(append(tt.hosts, machine)...).
				WithStatusSubresource(&infrav1.PhysicalHost{}).
				WithIndex(&infrav1.PhysicalHost{}, PhysicalHostStateIndex, func(o client.Object) []string {
					return []string{o.(*infrav1.PhysicalHost).Status.State}
				}).Build()
			r := &Beskar7MachineReconciler{Client: c, Scheme: scheme, Log: logr.Discard()}

			host, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), logr.Discard(), machine, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantClaim == "" {
				if host != nil {
					t.Fatalf("claimed %s, want no claim", host.Name)
				}
				return
			}
			if host == nil || host.Name != tt.wantClaim {
				t.Fatalf("claimed %v, want %s", host, tt.wantClaim)
			}
			for _, o := range tt.hosts {
				got := &infrav1.PhysicalHost{}
				if err := c.Get(context.Background(), client.ObjectKeyFromObject(o), got); err != nil {
					t.Fatal(err)
				}
				if claimed := got.Spec.ConsumerRef != nil; claimed != (got.Name == tt.wantClaim) {
					t.Fatalf("host %s claimed = %v", got.Name, claimed)
				}
			}
		})
	}
}
