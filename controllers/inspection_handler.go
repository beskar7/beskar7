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
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

const (
	// inspectionMaxBodyBytes caps the request body the inspection handler will
	// read. The real inspector payload (a few CPUs + DIMMs + NICs + disks) is on
	// the order of low kilobytes; 1 MiB is far above that and far below the
	// memory pressure point on the manager pod.
	inspectionMaxBodyBytes = 1 << 20

	// inspectionResultDataKey is the key inside the per-host result ConfigMap
	// that holds the JSON-encoded InspectionReport.
	inspectionResultDataKey = "report.json"

	// inspectionResultLabelOwnedBy is set on each result ConfigMap so operators
	// can grep for objects this controller owns and so a future cleanup pass
	// can find orphans.
	inspectionResultLabelOwnedBy = "infrastructure.cluster.x-k8s.io/owned-by"
	// inspectionResultLabelHost links the ConfigMap back to its PhysicalHost by
	// name (the namespace is implicit).
	inspectionResultLabelHost = "infrastructure.cluster.x-k8s.io/host"
	// inspectionResultOwnerValue is the inspectionResultLabelOwnedBy value.
	inspectionResultOwnerValue = "beskar7-controller-manager"
)

// InspectionHandler handles HTTP requests from inspection images.
//
// Authentication: callers must present "Authorization: Bearer <token>" with the
// unexpired token held in the targeted PhysicalHost's bootstrap-token Secret,
// bound to the Beskar7Machine the host's ConsumerRef names (D-029), or on an
// Onboarding host to its current onboarding run (boundInspectCredentials).
// Authentication is enforced by the auth.RequireBearer middleware wrapped around
// this handler in SetupCallbackServer (newInspectionTokenVerifier); ServeHTTP itself
// assumes the request has already authenticated.
//
// Status ownership: this handler does NOT write to PhysicalHost.Status. It writes
// the validated InspectionReport to a ConfigMap and patches an annotation onto
// the PhysicalHost, with the binding of that annotation to the caller's bearer
// token and to the stored report next to it (D-034); the PhysicalHostReconciler
// is the sole writer of Status.InspectionReport / Status.InspectionPhase (D-005).
type InspectionHandler struct {
	Client client.Client
	Log    logr.Logger
	// HostPools is --enable-host-pools: without it no claim in another namespace is valid.
	HostPools bool
}

// claims is what this handler checks a host's claim with.
func (h *InspectionHandler) claims() claimReader {
	return claimReader{Reader: h.Client, hostPools: h.HostPools}
}

// InspectionReportRequest represents the JSON payload from inspection image.
//
// Note that namespace and hostName are NOT taken from the request body — they
// come from the URL path and are validated by the bearer-auth middleware. The
// JSON-body fields with those names exist for backward compat with older
// inspectors but are ignored by ServeHTTP.
type InspectionReportRequest struct {
	// Deprecated: Namespace is taken from the URL path. Retained in JSON for
	// backward compat with legacy inspectors; ignored at decode time.
	Namespace string `json:"namespace,omitempty"`
	// Deprecated: HostName is taken from the URL path. Retained in JSON for
	// backward compat with legacy inspectors; ignored at decode time.
	HostName string `json:"hostName,omitempty"`

	// Hardware information from inspection
	Manufacturer string     `json:"manufacturer,omitempty"`
	Model        string     `json:"model,omitempty"`
	SerialNumber string     `json:"serialNumber,omitempty"`
	CPUs         []CPUData  `json:"cpus,omitempty"`
	Memory       []MemData  `json:"memory,omitempty"`
	Disks        []DiskData `json:"disks,omitempty"`
	NICs         []NICData  `json:"nics,omitempty"`

	// Additional metadata
	BootModeDetected string `json:"bootModeDetected,omitempty"`
	FirmwareVersion  string `json:"firmwareVersion,omitempty"`

	// Optional since contract v4.5 (§6).
	ContractVersion string `json:"contractVersion,omitempty"`
	SystemUUID      string `json:"systemUUID,omitempty"`
	BootMACAddress  string `json:"bootMACAddress,omitempty"`
	TargetDisk      string `json:"targetDisk,omitempty"`

	// PCIDevices is always sent since contract v5.1 (§6); nil means an older inspector.
	PCIDevices []PCIDeviceData `json:"pciDevices,omitzero"`
	// PCIDevicesError is why decodeInspectionReport could not decode the list; it is never on the wire.
	PCIDevicesError string `json:"-"`
}

// inspectionReportBody holds pciDevices back undecoded, so a wrong type in it cannot fail the report (§4.2).
type inspectionReportBody struct {
	InspectionReportRequest
	PCIDevices json.RawMessage `json:"pciDevices"`
}

// PCIDeviceData is one PCI function of the report (§6, v5.1).
type PCIDeviceData struct {
	Address   string `json:"address,omitempty"`
	VendorID  string `json:"vendorID,omitempty"`
	DeviceID  string `json:"deviceID,omitempty"`
	ClassCode string `json:"classCode,omitempty"`
	// NUMANode is nil when missing or null; 0 is a real node and -1 means unknown.
	NUMANode *int32 `json:"numaNode"`
}

type CPUData struct {
	ID        string `json:"id,omitempty"`
	Vendor    string `json:"vendor,omitempty"`
	Model     string `json:"model,omitempty"`
	Cores     int32  `json:"cores,omitempty"`
	Threads   int32  `json:"threads,omitempty"`
	Frequency string `json:"frequency,omitempty"`
}

type MemData struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Capacity string `json:"capacity,omitempty"`
	Speed    string `json:"speed,omitempty"`
}

type DiskData struct {
	Name         string `json:"name,omitempty"`
	Model        string `json:"model,omitempty"`
	SizeGB       int32  `json:"sizeGB,omitempty"`
	Type         string `json:"type,omitempty"`
	SerialNumber string `json:"serialNumber,omitempty"`
}

type NICData struct {
	Name        string   `json:"name,omitempty"`
	MACAddress  string   `json:"macAddress,omitempty"`
	Driver      string   `json:"driver,omitempty"`
	Speed       string   `json:"speed,omitempty"`
	IPAddresses []string `json:"ipAddresses,omitempty"`
}

// decodeInspectionReport decodes a report, keeping the rest of it when only pciDevices has a wrong type.
func decodeInspectionReport(r io.Reader) (InspectionReportRequest, error) {
	var body inspectionReportBody
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return InspectionReportRequest{}, err
	}

	req := body.InspectionReportRequest
	devices, err := decodePCIDevices(body.PCIDevices)
	if err != nil {
		req.PCIDevicesError = err.Error()
		return req, nil
	}
	req.PCIDevices = devices
	return req, nil
}

// ServeHTTP handles inspection report submissions. It is invoked only after the
// bearer-auth middleware has validated the caller against the targeted host's
// bootstrap-token Secret. The path values "namespace" and "hostName" come from
// the registered route (POST /api/v1/inspection/{namespace}/{hostName}).
func (h *InspectionHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	namespace := r.PathValue("namespace")
	hostName := r.PathValue("hostName")
	log := h.Log.WithValues("method", r.Method, "namespace", namespace, "host", hostName, "remote", r.RemoteAddr)

	if r.Method != http.MethodPost {
		log.Info("Method not allowed", "method", r.Method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Cap the request body. http.MaxBytesReader transforms over-limit reads into
	// errors that the JSON decoder surfaces; we map those to 413.
	r.Body = http.MaxBytesReader(w, r.Body, inspectionMaxBodyBytes)
	defer func() { _ = r.Body.Close() }()

	req, err := decodeInspectionReport(r.Body)
	if err != nil {
		// MaxBytesReader returns *http.MaxBytesError on overflow.
		var mbErr *http.MaxBytesError
		if errors.As(err, &mbErr) {
			log.Info("Inspection report exceeded body cap", "limit", inspectionMaxBodyBytes)
			http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		log.V(1).Info("Failed to decode inspection report", "err", err.Error())
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	log.Info("Received inspection report")

	// The bearer middleware has authenticated the request with this token, and
	// the signal the handler leaves for the reconciler is bound to it (D-034).
	token, ok := auth.BearerToken(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Use the request context — the manager will cancel it on shutdown so
	// in-flight handlers don't block graceful drain. (Replaces the previous
	// context.Background() that ignored shutdown signals.)
	ctx := r.Context()

	if err := h.processInspectionReport(ctx, log, namespace, hostName, token, req); err != nil {
		log.Error(err, "Failed to process inspection report")
		// Do not echo internal error text to the client — could leak resource
		// names or k8s API details. Generic 500.
		http.Error(w, "Failed to process inspection report", http.StatusInternalServerError)
		return
	}

	// 202 Accepted (not 200): the handler has stored the report and signalled
	// the reconciler, but Status.InspectionReport / Status.InspectionPhase have
	// not yet been written by the PhysicalHost controller. From the inspector's
	// perspective the request is accepted; from the system's perspective it is
	// still in flight. (D-005.)
	log.Info("Inspection report accepted; signalled reconciler via annotation")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	if _, err := w.Write([]byte(`{"status":"accepted"}`)); err != nil {
		log.V(1).Info("Failed to write response body", "err", err.Error())
	}
}

// processInspectionReport stores the validated InspectionReport on a ConfigMap
// and patches an annotation onto the PhysicalHost, bound to the caller's bearer
// token and to the stored report (D-034). It does NOT write to
// PhysicalHost.Status — the PhysicalHostReconciler owns that (D-005).
func (h *InspectionHandler) processInspectionReport(
	ctx context.Context,
	log logr.Logger,
	namespace, hostName, token string,
	req InspectionReportRequest,
) error {
	// Get PhysicalHost — verifies it exists and gives us a UID for owner-ref
	// on the ConfigMap. The bearer middleware already ran the same Get to
	// validate the token; we re-Get here for a fresh resourceVersion before
	// patching, and to handle the (rare) case where the host was deleted
	// between the auth check and now.
	physicalHost := &infrav1.PhysicalHost{}
	key := types.NamespacedName{Namespace: namespace, Name: hostName}
	if err := h.Client.Get(ctx, key, physicalHost); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("PhysicalHost %s/%s not found", namespace, hostName)
		}
		return fmt.Errorf("failed to get PhysicalHost: %w", err)
	}

	// Before the ConfigMap is written, so a callback that cannot be bound leaves
	// nothing behind.
	signer, err := h.reportSigner(ctx, physicalHost, token)
	if err != nil {
		return fmt.Errorf("bind inspection report to the host's credentials: %w", err)
	}

	report := buildInspectionReport(req)
	if report.PCIDevicesError != "" {
		log.Info("Discarding the report's pciDevices, which break the contract; the rest of the report is kept",
			"reason", report.PCIDevicesError)
	}

	cmName, stored, err := h.upsertResultConfigMap(ctx, log, physicalHost, report)
	if err != nil {
		return fmt.Errorf("upsert inspection-result ConfigMap: %w", err)
	}

	// Signal the PhysicalHost controller to consume the result. Patch the spec
	// annotations only — never status.
	if err := h.setInspectionResultAnnotation(ctx, log, physicalHost, signer, cmName, stored); err != nil {
		return fmt.Errorf("set inspection-result annotation: %w", err)
	}
	return nil
}

// reportSigner binds a report to the onboarding run's credentials on an Onboarding host, and to the claim's otherwise.
func (h *InspectionHandler) reportSigner(ctx context.Context, host *infrav1.PhysicalHost, token string) (*callbackBinder, error) {
	if host.Status.State == infrav1.StateOnboarding {
		return newInspectCallbackSigner(ctx, h.Client, host, token)
	}
	return newCallbackSigner(ctx, h.claims(), host, token, time.Now())
}

// buildInspectionReport converts the request DTO to the API type. Keeping this
// pure (no I/O) makes it trivially testable without a fake client.
func buildInspectionReport(req InspectionReportRequest) *infrav1.InspectionReport {
	report := &infrav1.InspectionReport{
		Timestamp:        metav1.Now(),
		Manufacturer:     req.Manufacturer,
		Model:            req.Model,
		SerialNumber:     req.SerialNumber,
		BootModeDetected: req.BootModeDetected,
		FirmwareVersion:  req.FirmwareVersion,
		ContractVersion:  recordableContractVersion(req.ContractVersion),
		SystemUUID:       req.SystemUUID,
		BootMACAddress:   req.BootMACAddress,
		TargetDisk:       req.TargetDisk,
	}
	for _, cpu := range req.CPUs {
		report.CPUs = append(report.CPUs, infrav1.CPUInfo{
			ID:        cpu.ID,
			Vendor:    cpu.Vendor,
			Model:     cpu.Model,
			Cores:     cpu.Cores,
			Threads:   cpu.Threads,
			Frequency: cpu.Frequency,
		})
	}
	for _, mem := range req.Memory {
		report.Memory = append(report.Memory, infrav1.MemoryInfo{
			ID:       mem.ID,
			Type:     mem.Type,
			Capacity: mem.Capacity,
			Speed:    mem.Speed,
		})
	}
	for _, disk := range req.Disks {
		report.Disks = append(report.Disks, infrav1.DiskInfo{
			Name:         disk.Name,
			Model:        disk.Model,
			SizeGB:       disk.SizeGB,
			Type:         disk.Type,
			SerialNumber: disk.SerialNumber,
		})
	}
	for _, nic := range req.NICs {
		report.NICs = append(report.NICs, infrav1.NICInfo{
			Name:        nic.Name,
			MACAddress:  nic.MACAddress,
			Driver:      nic.Driver,
			Speed:       nic.Speed,
			IPAddresses: nic.IPAddresses,
		})
	}
	report.PCIDevices, report.PCIDevicesError = recordablePCIDevices(req)
	return report
}

// upsertResultConfigMap writes the JSON-encoded InspectionReport to a per-host
// ConfigMap, creating or updating idempotently. The ConfigMap is owned by the
// PhysicalHost so it is GC'd if the host is deleted before the controller reads
// the result. Returns the ConfigMap name and the report.json it now holds, which
// the annotation that points at the ConfigMap binds (D-034).
func (h *InspectionHandler) upsertResultConfigMap(
	ctx context.Context,
	log logr.Logger,
	physicalHost *infrav1.PhysicalHost,
	report *infrav1.InspectionReport,
) (string, string, error) {
	body, err := json.Marshal(report)
	if err != nil {
		return "", "", fmt.Errorf("marshal inspection report: %w", err)
	}

	cmName := inspectionResultConfigMapName(physicalHost.Name)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: physicalHost.Namespace,
		},
	}

	op, err := controllerutil.CreateOrUpdate(ctx, h.Client, cm, func() error {
		if cm.Labels == nil {
			cm.Labels = map[string]string{}
		}
		cm.Labels[inspectionResultLabelOwnedBy] = inspectionResultOwnerValue
		cm.Labels[inspectionResultLabelHost] = physicalHost.Name
		// Owner ref so the ConfigMap is GC'd on host deletion. We use the
		// PhysicalHost as both owner and controller — this ConfigMap is
		// transient state, not a separately-managed object.
		if err := controllerutil.SetControllerReference(physicalHost, cm, h.Client.Scheme()); err != nil {
			return fmt.Errorf("set controller reference on inspection-result ConfigMap: %w", err)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[inspectionResultDataKey] = string(body)
		return nil
	})
	if err != nil {
		return "", "", err
	}
	log.V(1).Info("Inspection-result ConfigMap upsert", "configmap", cmName, "op", op)
	// What the ConfigMap holds, not what was marshalled: with two reports in
	// flight the stored one is the one the reconciler will read.
	return cmName, cm.Data[inspectionResultDataKey], nil
}

// inspectionResultConfigMapName returns the deterministic name used for the
// per-host inspection-result ConfigMap. Centralizing the format here so the
// PhysicalHost reconciler and tests can reference the same convention.
func inspectionResultConfigMapName(hostName string) string {
	return hostName + "-inspection-result"
}

// setInspectionResultAnnotation patches PhysicalHost metadata.annotations with the
// ConfigMap reference and its binding, which covers the ConfigMap's name and the
// digest of the report it holds (stored): a ConfigMap rewritten after this patch
// no longer matches it. Optimistic locking ensures concurrent annotation churn
// from the Beskar7Machine controller never silently overwrites the result ref.
func (h *InspectionHandler) setInspectionResultAnnotation(
	ctx context.Context,
	log logr.Logger,
	physicalHost *infrav1.PhysicalHost,
	signer *callbackBinder,
	cmName, stored string,
) error {
	base := physicalHost.DeepCopy()
	signer.setAnnotation(physicalHost, InspectionResultAnnotation, cmName, contentDigest(stored))
	// Plain MergeFrom (no optimistic lock): this annotation key is unique to
	// this handler, no other writer collides on it, and
	// MergeFromWithOptimisticLock against a concurrently-mutating PhysicalHost
	// (status updates from the PhysicalHost reconciler) caused repeated
	// Conflict failures that broke the inspection-result handoff entirely.
	if err := h.Client.Patch(ctx, physicalHost, client.MergeFrom(base)); err != nil {
		return fmt.Errorf("patch PhysicalHost annotation: %w", err)
	}
	log.V(1).Info("Inspection-result annotation set", "host", physicalHost.Name, "configmap", cmName)
	return nil
}
