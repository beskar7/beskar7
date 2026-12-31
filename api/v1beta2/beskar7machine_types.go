/*
Copyright 2025 The Beskar7 Authors.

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

package v1beta2

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ipamv1 "sigs.k8s.io/cluster-api/api/ipam/v1beta2"
)

// Condition types on Beskar7Machine. All are metav1.Condition (Cluster API
// v1beta2 contract): Ready is the summary CAPI mirrors into the owning
// Machine's InfrastructureReady condition, and Paused reflects
// Cluster.spec.paused / the cluster.x-k8s.io/paused annotation.
const (
	// InfrastructureReadyCondition reports on the readiness of the infrastructure provider.
	InfrastructureReadyCondition = "InfrastructureReady"
	// PhysicalHostAssociatedCondition indicates whether the Beskar7Machine has
	// successfully associated with a PhysicalHost.
	PhysicalHostAssociatedCondition = "PhysicalHostAssociated"
	// BootstrapDataReadyCondition indicates the bootstrap data secret named by
	// Machine.Spec.Bootstrap.DataSecretName is present and the per-host bootstrap
	// URL has been signaled to the PhysicalHost.
	BootstrapDataReadyCondition = "BootstrapDataReady"
	// NodeProviderIDReadyCondition reports whether the workload cluster Node
	// named after the owner Machine carries this machine's ProviderID. It is
	// not part of the Ready summary: the Node joins after the machine is Ready.
	NodeProviderIDReadyCondition = "NodeProviderIDReady"
)

// Reasons for the True state of the Beskar7Machine conditions (metav1.Condition
// requires one) and for the terminal phase.
const (
	// ProvisionedReason (InfrastructureReady=True): the host is provisioned and
	// the ProviderID is set.
	ProvisionedReason = "Provisioned"
	// PhysicalHostAssociatedReason (PhysicalHostAssociated=True): a PhysicalHost
	// is claimed for this machine.
	PhysicalHostAssociatedReason = "PhysicalHostAssociated"
	// BootstrapDataReadyReason (BootstrapDataReady=True): the bootstrap data
	// Secret exists and the per-host bootstrap URL has been signalled.
	BootstrapDataReadyReason = "BootstrapDataReady"
	// NodeProviderIDSetReason (NodeProviderIDReady=True): the Node carries the
	// machine's ProviderID.
	NodeProviderIDSetReason = "NodeProviderIDSet"
	// PhasePending is the Status.Phase while the claimed PhysicalHost is in a
	// state the machine waits on, such as InUse before the inspection starts.
	PhasePending = "Pending"
	// PhaseInspecting is the Status.Phase while the claimed host boots the
	// inspector and reports its hardware.
	PhaseInspecting = "Inspecting"
	// PhaseProvisioning is the Status.Phase while the inspector writes the image
	// to the claimed host.
	PhaseProvisioning = "Provisioning"
	// PhaseProvisioned is the Status.Phase once the host is Ready and the machine
	// reports Ready and the ProviderID.
	PhaseProvisioned = "Provisioned"
	// PhaseFailed is the Status.Phase of a machine that hit a terminal failure.
	// It is the terminal marker: the controller stops reconciling such a machine
	// (deletion still works), and Ready/InfrastructureReady carry the reason.
	PhaseFailed = "Failed"
)

// Reasons for condition failures
const (
	// PhysicalHostAssociationFailedReason (Severity=Warning) indicates that the Beskar7Machine
	// failed to associate with a PhysicalHost.
	PhysicalHostAssociationFailedReason string = "PhysicalHostAssociationFailed"
	// WaitingForPhysicalHostReason (Severity=Info) indicates that the Beskar7Machine
	// is waiting for an available PhysicalHost to be claimed.
	WaitingForPhysicalHostReason string = "WaitingForPhysicalHost"

	// NoMatchingPhysicalHostReason (Severity=Info) documents that the machine is
	// waiting because no Available PhysicalHost satisfies its placement
	// constraint — its HostSelector, the failure domain CAPI assigned to the
	// owning Machine, or both — as opposed to WaitingForPhysicalHost, where the
	// inventory itself is empty.
	NoMatchingPhysicalHostReason string = "NoMatchingPhysicalHost"
	// WaitingForHostReason (Severity=Info) indicates waiting for a host (alias for compatibility)
	WaitingForHostReason string = "WaitingForHost"
	// PhysicalHostNotReadyReason (Severity=Info) indicates that the associated PhysicalHost
	// is not yet in a Ready state (e.g., still provisioning).
	PhysicalHostNotReadyReason string = "PhysicalHostNotReady"
	// PhysicalHostErrorReason (Severity=Error, terminal) indicates that the associated
	// PhysicalHost is in an Error state that needs a change to clear — refused or
	// missing credentials, a rejected certificate. An unreachable BMC is not one
	// of them, nor is a credentials Secret that does not authorise the host's
	// address, nor an address the credentials gate refuses to parse: see
	// WaitingForBMCReason.
	PhysicalHostErrorReason string = "PhysicalHostError"
	// WaitingForBMCReason (Severity=Info, not terminal) indicates that the associated
	// PhysicalHost cannot use its BMC right now: its RedfishConnectionReady condition
	// is False with BMCUnreachable (an outage, which clears by itself while the host
	// keeps retrying) or CredentialsNotAuthorized (its credentials Secret lacks the
	// D-030 annotations for its address, which annotating the Secret clears). The
	// machine waits and carries on once the host is healthy again.
	WaitingForBMCReason string = "WaitingForBMC"
	// WaitingForNetworkDataReason (Severity=Info, not terminal) indicates that the
	// associated PhysicalHost names a network data Secret that cannot be served
	// yet: its NetworkDataReady condition is not True for its current spec. The
	// host is not booted, so nothing is wiped, and the machine carries on once
	// the Secret is fixed.
	WaitingForNetworkDataReason string = "WaitingForNetworkData"
	// WaitingForIPAddressReason (not terminal) indicates that the machine waits for
	// an address of its spec.networkData: an IPAddressClaim is not bound, or cannot
	// be used. No PhysicalHost is claimed while it lasts. The message names each
	// claim, with the claim's own reason, such as PoolExhausted.
	WaitingForIPAddressReason string = "WaitingForIPAddress"
	// InvalidNetworkDataReason (terminal) indicates that spec.networkData cannot be
	// used: its template does not parse, or uses something that is not allowed or
	// not there. It never holds a PhysicalHost. The spec has to change: fix the
	// template and roll the machine.
	InvalidNetworkDataReason string = "InvalidNetworkData"
	// ReleasePhysicalHostFailedReason (Severity=Warning) indicates that releasing the
	// associated PhysicalHost failed during deletion.
	ReleasePhysicalHostFailedReason string = "ReleasePhysicalHostFailed"
	// ReleaseIPAddressFailedReason indicates that the machine is being deleted and
	// its IPAddressClaims cannot be deleted, or kept, because the API server refuses
	// it. The finalizer stays until that works, or an address could go back to its
	// pool while the old OS still uses it.
	ReleaseIPAddressFailedReason string = "ReleaseIPAddressFailed"
	// WaitingForBootstrapDataReason (Severity=Info) indicates that
	// Machine.Spec.Bootstrap.DataSecretName is not yet set by the bootstrap provider.
	WaitingForBootstrapDataReason string = "WaitingForBootstrapData"
	// WaitingForTargetImageDigestReason (not terminal) indicates that the machine
	// names its image digest by URL (spec.targetImageDigestURL, D-038) and the
	// controller has not been able to resolve it: the checksum file could not be
	// fetched, or holds no usable entry for the image. No PhysicalHost is claimed
	// while it lasts, so nothing is held for a digest that does not resolve. The
	// operator can fix the file or the URL; the controller retries with a
	// backoff of 30 seconds to 5 minutes. The message names the URL's host and a
	// fixed reason, never anything the server sent.
	WaitingForTargetImageDigestReason string = "WaitingForTargetImageDigest"
	// BootstrapDataUnavailableReason (Severity=Error, terminal) indicates that the named
	// bootstrap data Secret was not found in the Beskar7Machine's namespace.
	BootstrapDataUnavailableReason string = "BootstrapDataUnavailable"
	// BootstrapFormatUnsupportedReason (terminal) indicates that a Generic
	// machine's bootstrap data Secret names a format other than cloud-config,
	// which its config drive cannot place. The bootstrap config has to change.
	BootstrapFormatUnsupportedReason string = "BootstrapFormatUnsupported"
	// InspectorContractUnsupportedReason (terminal) indicates an inspector contract too old for the machine.
	InspectorContractUnsupportedReason string = "InspectorContractUnsupported"
	// InvalidMachineHostnameReason (terminal) indicates that a Generic machine's
	// owner Machine name is not a single DNS label, so it cannot be the Node's hostname.
	InvalidMachineHostnameReason string = "InvalidMachineHostname"
	// HardwareRequirementsNotMetReason (Severity=Error, terminal) indicates that the
	// inspection report shows the host does not meet the Beskar7Machine's
	// HardwareRequirements (CPU/memory/disk/PCI devices/target disk). The BMC's hardware cannot change at
	// runtime, so this is terminal — the operator must lower the requirements,
	// allocate to a different host, or replace the hardware.
	HardwareRequirementsNotMetReason string = "HardwareRequirementsNotMet"
	// InvalidHostSelectorReason (Severity=Error, terminal) indicates that the
	// Beskar7Machine's HostSelector cannot be parsed (for example an unknown
	// matchExpressions operator). Such a selector can never match, so the spec
	// has to change: fix the template and roll the machine.
	InvalidHostSelectorReason string = "InvalidHostSelector"
	// InspectionTimedOutReason (Severity=Error, terminal) indicates that the inspection
	// image did not POST a report within DefaultInspectionTimeout. Likely causes:
	// misconfigured iPXE, host couldn't reach the manager's callback endpoint, or an
	// inspection image bug. Terminal because the controller has no way to recover
	// automatically; the operator must investigate and either delete-and-recreate the
	// Beskar7Machine or fix the iPXE setup.
	InspectionTimedOutReason string = "InspectionTimedOut"
	// DeploymentFailedReason (Severity=Error, terminal) indicates that the inspector
	// explicitly reported a deploy failure via POST /api/v1/provision-failed (v4.1).
	// Distinct from DeploymentTimedOut (timeout waiting for the callback) and from
	// PhysicalHostError (Redfish/BMC-level error). Use this reason when the inspector
	// itself signals that the image fetch, digest verify, disk write, or COS_OEM
	// inject failed and provisioning cannot proceed.
	DeploymentFailedReason string = "DeploymentFailed"
	// WaitingForHostAdoptionReason (not terminal) indicates that
	// this machine's ProviderID already names the PhysicalHost it finds InUse —
	// it held that host at Ready before — so the host is not a fresh claim and
	// must not be re-inspected. Most commonly seen right after a `clusterctl
	// move`, which only Creates objects on the target and drops status
	// (mover.go), so a moved host always lands at State InUse/"" even though
	// its ProviderID-holding machine already provisioned it (D-028). The host's
	// own reconcile restores Ready from that same ProviderID
	// (adoptProvisionedClaim) and wakes this machine through the existing
	// PhysicalHost watch once it does.
	WaitingForHostAdoptionReason string = "WaitingForHostAdoption"
	// BootstrapCredentialsConflictReason (not terminal) indicates that a Secret
	// the PhysicalHost does not own sits under the host's "<host>-bootstrap-token"
	// name, so the controller cannot store the host's callback credentials. It
	// never takes such a Secret over, and the callback server never accepts
	// one (D-031). Deleting the Secret clears it: the next pass mints into a
	// fresh one.
	BootstrapCredentialsConflictReason string = "BootstrapCredentialsConflict"
	// NodeNotFoundReason (NodeProviderIDReady=False, not terminal): the
	// workload cluster has no Node named after the owner Machine yet, which is
	// normal while the host boots and joins.
	NodeNotFoundReason string = "NodeNotFound"
	// NodeProviderIDMismatchReason (NodeProviderIDReady=False, not terminal):
	// the Node carries a different, non-empty providerID, which the API server
	// does not allow to change. Cluster API cannot link the Node to the Machine
	// until the Node is recreated with the right one.
	NodeProviderIDMismatchReason string = "NodeProviderIDMismatch"
	// WorkloadClusterUnreachableReason (NodeProviderIDReady=False, not
	// terminal): the controller has no working client for the workload
	// cluster, for example while its control plane is still coming up.
	WorkloadClusterUnreachableReason string = "WorkloadClusterUnreachable"
)

// Beskar7MachineSpec defines the desired state of Beskar7Machine.
// Simplified for iPXE + inspection workflow.
//
// The rules below also run where this spec is embedded, in
// Beskar7MachineTemplate (spec.template.spec). The immutability rules sit on
// Beskar7Machine.Spec instead, so a template stays editable for ClusterClass.
// +kubebuilder:validation:XValidation:rule="has(self.targetImageDigest) != has(self.targetImageDigestURL)",message="set exactly one of targetImageDigest and targetImageDigestURL"
// +kubebuilder:validation:XValidation:rule="!self.targetImageURL.startsWith('oci://') || !has(self.targetImageDigestURL)",message="targetImageDigestURL cannot be used with an oci:// targetImageURL: set targetImageDigest to the manifest digest"
// +kubebuilder:validation:XValidation:rule="!has(self.targetDisk) || !has(self.hardwareRequirements) || !has(self.hardwareRequirements.targetDisk)",message="targetDisk and hardwareRequirements.targetDisk cannot be used together"
type Beskar7MachineSpec struct {
	// ProviderID is the unique identifier as specified by the cloud provider.
	// Format b7://<namespace>/<physicalhost-name>; set once the host is
	// provisioned, and mirrored by Cluster API into the owning Machine.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	ProviderID string `json:"providerID,omitempty"`

	// InspectionImageURL is the base URL of a location serving the inspection
	// image's boot artifacts. The controller renders an iPXE script that boots
	// "<InspectionImageURL>/vmlinuz" with "<InspectionImageURL>/initrd.img" as
	// the initrd (contract v2+ §4.1; see controllers/boot_handler.go). It is
	// not itself an iPXE script or a single kernel/initrd URL — both artifacts
	// must be reachable under this one base URL. The inspection image collects
	// hardware information and reports it back to Beskar7.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern="^https?://[^\\s]+$"
	InspectionImageURL string `json:"inspectionImageURL"`

	// TargetImageURL is the URL of the whole-disk raw image the inspector
	// writes to the target disk during provisioning: a Kairos image, or a cloud
	// image when TargetImageLayout is Generic. The image is served over
	// http(s); integrity is verified by the inspector against TargetImageDigest
	// (digest pinning, not TLS — see contract §8.1). Plain HTTP is permitted
	// because the digest is the sole integrity and authenticity anchor for the
	// OS image.
	//
	// An oci://<registry>/<repository>[:<tag>] URL names a raw disk image stored
	// as a chunked OCI artifact (contract v5.3 §8.3). TargetImageDigest is then the
	// digest of the image's manifest, and is what selects it: the tag is
	// informational and is never resolved. The registry must allow anonymous
	// pulls. It needs an inspector at contract v5.3 or later.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern="^(https?://[^\\s]+|oci://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:([0-9]{1,4}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?(/[a-z0-9]+((\\.|_|__|-+)[a-z0-9]+)*)+(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?)$"
	TargetImageURL string `json:"targetImageURL"`

	// TargetImageDigest is the expected SHA-256 digest of the bytes at
	// TargetImageURL, formatted as "sha256:<64-lowercase-hex>". The inspector
	// verifies the written image against this digest and refuses to proceed to
	// mount, inject user-data, or reboot on a mismatch (contract §8.1). It is
	// the sole integrity and authenticity anchor for the OS image — the image
	// is fetched over plain HTTP and there is no signature; the operator must
	// compute this digest over the exact, pinned artifact served at TargetImageURL.
	// For an oci:// TargetImageURL it is the digest of the image's manifest.
	//
	// Exactly one of TargetImageDigest and TargetImageDigestURL must be set.
	// +optional
	// +kubebuilder:validation:Pattern="^sha256:[a-f0-9]{64}$"
	TargetImageDigest string `json:"targetImageDigest,omitempty"`

	// TargetImageDigestURL is an HTTPS URL of a checksum file the controller
	// reads to learn the digest, instead of the operator pasting it into
	// TargetImageDigest (D-038). The file is in sha256sum format
	// ("<64 hex>  <name>" or "<64 hex> *<name>"), BSD format
	// ("SHA256 (<name>) = <64 hex>"), or a single bare 64-hex digest. The entry
	// used is the one named like the last path segment of TargetImageURL.
	//
	// The controller fetches the file once, before it claims a host, and pins
	// the result in status.targetImageDigest: a run in flight, and a
	// re-provisioning of the same machine, keep that digest even if the file
	// changes. The fetch is HTTPS only with verified TLS, capped at 10 seconds
	// and 64 KiB, and follows at most 3 redirects, all to the same host.
	//
	// This moves the integrity anchor of the OS image from this spec to whoever
	// controls the checksum file, and from there to every machine that reads
	// it. Point it at a versioned file that does not change after publication:
	// a mutable file lets machines of one MachineDeployment get different
	// images. The URL must not carry credentials. A URL that does not resolve
	// holds the machine at InfrastructureReady=False with reason
	// WaitingForTargetImageDigest and claims no host.
	//
	// Exactly one of TargetImageDigest and TargetImageDigestURL must be set.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern="^https://[^\\s]+$"
	TargetImageDigestURL string `json:"targetImageDigestURL,omitempty"`

	// TargetImageLayout says how the inspector places the per-host data (the
	// bootstrap user-data, the provider ID and the network data) on the disk
	// after writing the image (contract v5 §9.5). Kairos, the default when
	// unset, writes it to the image's COS_OEM partition. Generic adds a small
	// cloud-init NoCloud config drive (CIDATA) at the end of the disk, for cloud
	// images such as Ubuntu, Debian or RHEL-like ones. Generic needs an
	// inspector at contract v5 or later, a bootstrap Secret in cloud-config
	// format, and an owner Machine whose name is a single DNS label.
	// +optional
	TargetImageLayout TargetImageLayout `json:"targetImageLayout,omitempty"`

	// TargetDisk optionally pins the disk the inspector writes the OS image to:
	// a kernel name (/dev/nvme0n1, sda) or, with inspector v0.9.0 or later, a
	// /dev/disk/by-id or /dev/disk/by-path link. An older inspector cannot resolve
	// a link, and the provisioning run fails. A kernel name follows the order the
	// disks are probed in, so on a host with several disks it can name a different
	// disk on a later boot. When set, the inspector uses exactly that device and
	// aborts (never falling back) if it is missing or ineligible; when empty, the
	// inspector auto-selects the smallest eligible disk (contract §5 beskar7.disk,
	// §9.1 step 2). To describe the disk instead of naming it, use
	// hardwareRequirements.targetDisk; the two cannot be used together. Non-secret.
	// +kubebuilder:validation:Pattern="^[A-Za-z0-9._:/+-]+$"
	// +optional
	TargetDisk string `json:"targetDisk,omitempty"`

	// StaticIP pins a static IPv4 address on the provisioning NIC instead of
	// DHCP. For use on DHCP-less or VLAN-pinned provisioning networks where no
	// DHCP server is present (contract v3 §5 beskar7.ip, §8.2).
	//
	// Format: the kernel ip= subset "<ip>::<gw>:<mask>[:<dns>]" where:
	//   - <ip>   dotted IPv4 (required)
	//   - ::     always-empty server-IP field (two colons; required separator)
	//   - <gw>   dotted IPv4 default gateway (optional; omit for a gateway-less net)
	//   - <mask> dotted IPv4 netmask (255.255.255.0) or bare CIDR prefix (0–32)
	//   - <dns>  dotted IPv4 resolver (optional)
	//
	// Examples:
	//   "192.168.150.10::192.168.150.1:255.255.255.0"
	//   "10.0.0.5:::24:8.8.8.8"
	//
	// When set, /boot renders this value as beskar7.ip=<value> on the inspector
	// kernel cmdline; the inspector then configures the selected NIC statically
	// and skips DHCP entirely. When empty, DHCP is used (the default).
	//
	// The inspector selects the NIC to configure by BOOTIF (if present on the
	// cmdline), then falls back to its single NIC or the DHCP-race winner on
	// multi-NIC hosts (§8.2). A multi-NIC host using beskar7.ip without BOOTIF
	// is rejected by the inspector.
	//
	// Non-secret. The controller validates this field server-side at render time
	// regardless of CRD admission (C-1a injection guard, SEC-7).
	// +kubebuilder:validation:Pattern=`^([0-9]{1,3}\.){3}[0-9]{1,3}::(([0-9]{1,3}\.){3}[0-9]{1,3})?:(([0-9]{1,3}\.){3}[0-9]{1,3}|[0-9]{1,2})(:([0-9]{1,3}\.){3}[0-9]{1,3})?$`
	// +optional
	StaticIP *string `json:"staticIP,omitempty"`

	// HardwareRequirements specifies minimum hardware requirements for this machine.
	// The inspection phase will validate against these requirements.
	// +optional
	HardwareRequirements *HardwareRequirements `json:"hardwareRequirements,omitempty"`

	// HostSelector restricts which PhysicalHosts this machine may claim, by the
	// hosts' labels. Standard label-selector semantics: matchLabels ANDed with
	// matchExpressions. An absent or empty selector allows any Available host,
	// which is the behaviour before this field existed. It is ANDed with the
	// failure domain CAPI assigns to the owning Machine, when there is one.
	// Use it to give a control plane and a worker pool disjoint inventories,
	// or to pin a pool to a rack. A selector that cannot be parsed is a
	// terminal failure (InvalidHostSelector): it can never match, so the spec
	// has to change.
	// +optional
	HostSelector *metav1.LabelSelector `json:"hostSelector,omitempty"`

	// PoolRef names a PhysicalHostPool to claim a host from, instead of the
	// machine's own namespace. Only members of that pool are considered, with no
	// fallback; HostSelector and the failure domain still apply. The pool must
	// grant the machine's namespace, otherwise the machine waits with
	// PoolNotAvailable. Immutable on a Beskar7Machine. A template may change it:
	// Cluster API rolls the machines only when the template is rotated, as
	// ClusterClass does, and an in-place edit reaches only machines created after
	// it.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +optional
	PoolRef string `json:"poolRef,omitempty"`

	// NetworkData configures the installed OS's network for this machine: a
	// template, and IP addresses from Cluster API IPAM pools to fill it with.
	// The machine claims a host only once every address is bound. Immutable on a
	// Beskar7Machine; a template may change it.
	// +optional
	NetworkData *MachineNetworkData `json:"networkData,omitempty"`
}

// MachineNetworkData is a network configuration rendered for one machine.
type MachineNetworkData struct {
	// Addresses are the IP addresses to get before a host is claimed, one per
	// entry. Each has one IP family, so dual stack takes two entries.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Addresses []MachineNetworkAddress `json:"addresses,omitempty"`

	// Template is a cloud-init network-config (version 2) with Go template
	// actions. It can use .BootNIC and, inside {{range .NICs}}, each NIC, with
	// MAC, Driver, Speed and Name; .Addresses.<name>, with Address, Prefix, CIDR
	// and Gateway; and .Machine.Name. Only if, range, eq, ne, and, or and not are
	// allowed, and a range cannot be inside another. Inside a range, $ reaches
	// the values outside it. A template that breaks these rules is a terminal
	// failure (InvalidNetworkData). At most 16 KiB. Anyone who can read the
	// machine can read it, so it must not hold a secret.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=16384
	Template string `json:"template"`
}

// MachineNetworkAddress is one IP address a machine gets from a pool.
type MachineNetworkAddress struct {
	// Name is what the template calls the address: .Addresses.<name>.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9]*$`
	Name string `json:"name"`

	// PoolRef names the pool of a Cluster API IPAM provider, for example an
	// InClusterIPPool in the machine's namespace.
	PoolRef ipamv1.IPPoolReference `json:"poolRef"`
}

// TargetImageLayout says how the per-host data lands on the target disk.
// +kubebuilder:validation:Enum=Kairos;Generic
type TargetImageLayout string

const (
	// TargetImageLayoutKairos writes the per-host data to the image's COS_OEM partition. The default.
	TargetImageLayoutKairos TargetImageLayout = "Kairos"
	// TargetImageLayoutGeneric writes it to a cloud-init NoCloud config drive at the end of the disk.
	TargetImageLayoutGeneric TargetImageLayout = "Generic"
)

// EffectiveTargetImageLayout is TargetImageLayout, with unset meaning Kairos.
func (s *Beskar7MachineSpec) EffectiveTargetImageLayout() TargetImageLayout {
	if s.TargetImageLayout == "" {
		return TargetImageLayoutKairos
	}
	return s.TargetImageLayout
}

// TargetDiskRequirements returns what the machine asks of its target disk, or nil.
func (s *Beskar7MachineSpec) TargetDiskRequirements() *TargetDiskRequirements {
	if s.HardwareRequirements == nil {
		return nil
	}
	return s.HardwareRequirements.TargetDisk
}

// HardwareMatchPoint says when a machine's HardwareRequirements are checked.
// +kubebuilder:validation:Enum=Inspection;Claim
type HardwareMatchPoint string

const (
	// HardwareMatchAtInspection checks the requirements only against the report
	// of the claim's own inspection run; a miss is terminal. This is the default.
	HardwareMatchAtInspection HardwareMatchPoint = "Inspection"
	// HardwareMatchAtClaim additionally makes the requirements a claim filter: a
	// host is claimed only if it already holds an inspection report, left by an
	// earlier run, that meets them. A host without one, or with one that falls
	// short, is skipped and the machine waits with NoMatchingPhysicalHost.
	HardwareMatchAtClaim HardwareMatchPoint = "Claim"
)

// HardwareRequirements specifies hardware requirements for a machine.
type HardwareRequirements struct {
	// MatchAt says when the requirements are checked. Inspection (the default)
	// checks them after the claimed host's inspection and treats a miss as
	// terminal. Claim also requires a host to already hold an inspection report
	// that meets them before it is claimed, and so only matches hosts inspected
	// by an earlier claim; the claim's own fresh report is still validated and a
	// miss there stays terminal. Claim has no effect while no requirement below is set.
	// +optional
	// +kubebuilder:default=Inspection
	MatchAt HardwareMatchPoint `json:"matchAt,omitempty"`

	// MinCPUCores is the minimum number of CPU cores required.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MinCPUCores int32 `json:"minCPUCores,omitempty"`

	// MinMemoryGB is the minimum amount of memory in GB required.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MinMemoryGB int32 `json:"minMemoryGB,omitempty"`

	// MinDiskGB is the minimum total disk space in GB across all disks in the
	// inspection report. It does not require any single disk, including the image
	// target disk, to meet this size.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MinDiskGB int32 `json:"minDiskGB,omitempty"`

	// PCIDevices lists the PCI devices required, such as GPUs or DPUs. Every
	// entry must be met. Entries are counted apart, so one device can count
	// towards several. A report that lists no PCI devices meets none of them, so
	// this needs an inspector at contract v5.1 or later.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	PCIDevices []PCIDeviceRequirement `json:"pciDevices,omitempty"`

	// TargetDisk describes the disk the OS image is written to, by size, type and
	// model. The inspector takes the smallest eligible disk that meets it, and the
	// machine fails, with nothing written, when none does. It needs an inspector
	// at contract v5.4 or later: an older one always takes the smallest eligible
	// disk, and the machine fails unless that disk meets it too.
	// +optional
	TargetDisk *TargetDiskRequirements `json:"targetDisk,omitempty"`
}

// Beskar7MachineInitializationStatus carries CAPI v1beta2 contract fields
// describing one-shot initialisation milestones of the infrastructure machine.
// CAPI core lifts `status.initialization.provisioned` from the
// InfrastructureMachine into the parent Machine's
// `status.initialization.infrastructureProvisioned`.
// +kubebuilder:validation:MinProperties=1
type Beskar7MachineInitializationStatus struct {
	// Provisioned is true when the machine is fully provisioned: the host has
	// been claimed, inspected, and the ProviderID is set. The Beskar7Machine
	// controller sets this in lockstep with status.ready=true.
	// +optional
	Provisioned *bool `json:"provisioned,omitempty"`
}

// Beskar7MachineStatus defines the observed state of Beskar7Machine.
type Beskar7MachineStatus struct {
	// Ready indicates whether the machine is ready
	Ready bool `json:"ready,omitempty"`

	// Initialization carries CAPI v1beta2 contract initialisation milestones.
	// On CAPI v1.10+ the Machine controller surfaces this into
	// `Machine.status.initialization.infrastructureProvisioned`. Without it,
	// CAPI never advances the Machine past Pending and never marks the parent
	// Cluster as available.
	// +optional
	Initialization Beskar7MachineInitializationStatus `json:"initialization,omitempty,omitzero"`

	// Phase represents the current phase of the machine
	Phase *string `json:"phase,omitempty"`

	// Addresses is not filled in. Earlier releases copied it from the
	// PhysicalHost, which read it from the BMC; the controller now clears any
	// value left from then. The field stays because v1beta2 only adds fields.
	Addresses []clusterv1.MachineAddress `json:"addresses,omitempty"`

	// TargetImageDigest is the digest the controller resolved from
	// spec.targetImageDigestURL and pinned (D-038), formatted
	// "sha256:<64-lowercase-hex>". /boot renders it as beskar7.target-digest when
	// spec.targetImageDigest is unset. It is resolved once, before a host is
	// claimed, and not changed while a host is claimed, so a run in flight never
	// switches digest. It is never kept when spec.targetImageDigest is set.
	// +optional
	// +kubebuilder:validation:Pattern="^sha256:[a-f0-9]{64}$"
	TargetImageDigest string `json:"targetImageDigest,omitempty"`

	// TargetImageDigestURL is the spec.targetImageDigestURL that
	// status.targetImageDigest was resolved from.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	TargetImageDigestURL string `json:"targetImageDigestURL,omitempty"`

	// Conditions defines current service state of the Beskar7Machine. Ready is
	// the summary condition Cluster API mirrors into the owning Machine; a
	// terminal failure is Ready=False and InfrastructureReady=False with the
	// failure reason, together with Phase=Failed.
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=32
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=beskar7machines,scope=Namespaced,categories=cluster-api
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:printcolumn:name="Cluster",type="string",JSONPath=".metadata.labels.cluster\\.x-k8s\\.io/cluster-name",description="Cluster to which this Beskar7Machine belongs"
// +kubebuilder:printcolumn:name="Machine",type="string",JSONPath=".metadata.labels.cluster\\.x-k8s\\.io/machine-name",description="Machine to which this Beskar7Machine belongs"
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase",description="Beskar7Machine phase"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp",description="Time duration since creation of Beskar7Machine"
// +kubebuilder:object:generate=true
// +kubebuilder:metadata:labels=cluster.x-k8s.io/v1beta2=v1beta2
// +kubebuilder:metadata:labels="clusterctl.cluster.x-k8s.io="
// +kubebuilder:metadata:labels=cluster.x-k8s.io/provider=infrastructure-beskar7
// Beskar7Machine is the Schema for the beskar7machines API.
//
// clusterctl.cluster.x-k8s.io and cluster.x-k8s.io/provider: see Beskar7Cluster.
type Beskar7Machine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Not on Beskar7MachineSpec: Cluster API dry-runs a changed template before it
	// rotates it, and a transition rule there would reject that dry-run.
	// +kubebuilder:validation:XValidation:rule="has(self.poolRef) == has(oldSelf.poolRef)",message="poolRef cannot be added or removed"
	// +kubebuilder:validation:XValidation:rule="!has(self.poolRef) || !has(oldSelf.poolRef) || self.poolRef == oldSelf.poolRef",message="poolRef is immutable"
	// +kubebuilder:validation:XValidation:rule="(has(self.targetImageLayout) ? self.targetImageLayout : 'Kairos') == (has(oldSelf.targetImageLayout) ? oldSelf.targetImageLayout : 'Kairos')",message="targetImageLayout is immutable"
	// +kubebuilder:validation:XValidation:rule="has(self.networkData) == has(oldSelf.networkData)",message="networkData cannot be added or removed"
	// +kubebuilder:validation:XValidation:rule="!has(self.networkData) || !has(oldSelf.networkData) || self.networkData == oldSelf.networkData",message="networkData is immutable"
	Spec   Beskar7MachineSpec   `json:"spec,omitempty"`
	Status Beskar7MachineStatus `json:"status,omitempty"`
}

// GetConditions returns the conditions of the Beskar7Machine (conditions.Getter).
func (m *Beskar7Machine) GetConditions() []metav1.Condition {
	return m.Status.Conditions
}

// SetConditions sets the conditions of the Beskar7Machine (conditions.Setter).
func (m *Beskar7Machine) SetConditions(conditions []metav1.Condition) {
	m.Status.Conditions = conditions
}

// +kubebuilder:object:root=true

// Beskar7MachineList contains a list of Beskar7Machine.
type Beskar7MachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Beskar7Machine `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Beskar7Machine{}, &Beskar7MachineList{})
}
