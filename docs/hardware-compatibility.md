# Hardware Compatibility

> **Audience:** Operators

This document describes Beskar7's hardware compatibility and requirements.

## Overview

A host has to be compatible in two places:

- **Its BMC**, which the controller drives over Redfish. See
  [Vendor compatibility](#vendor-compatibility).
- **Its NIC and storage controller**, which the inspector — the initramfs the
  host network-boots into — needs a driver for. Without one it cannot call back,
  or cannot find a disk to write. See [Host hardware](#host-hardware-nics-and-storage).

Beskar7 has no vendor-specific code paths: one code path drives every BMC through a small set of standard Redfish operations on the first `ComputerSystem` it finds:

- **Power management** - `ComputerSystem.Reset` with `On`, `GracefulShutdown`, `ForceOff` and `ForceRestart`
- **PXE boot override** - `Boot` set to target `Pxe`, enabled `Once`, and mode `UEFI` when the BMC reports a mode; cleared with enabled `Disabled` and target `None`
- **System information** - power state, manufacturer, model, serial, and addresses from `EthernetInterfaces` (with `NetworkInterfaces` as a fallback)

## Requirements

### BMC Requirements

Your server's BMC must support:

1. **Redfish API.** Beskar7 does not check the Redfish version.
2. **Power control** (`ComputerSystem.Reset` on the system, `/redfish/v1/Systems/{id}/Actions/ComputerSystem.Reset`)
3. **Boot source control** (the system's `Boot.BootSourceOverrideTarget` and `Boot.BootSourceOverrideEnabled`)
4. **Network accessibility** (BMC must be reachable from Kubernetes cluster)

Beskar7 uses the first `ComputerSystem` in the `Systems` collection. It does not select a system by ID.

### Network Requirements

1. **BMC Network** - Controller can reach the BMC at the address and port in `spec.redfishConnection.address` (443 for a plain `https://` address)
2. **Provisioning Network** - Server can PXE boot and reach boot server
3. **Optional:** Separate networks for management, provisioning, and production

See [iPXE Setup Guide](ipxe-setup.md) for network architecture examples.

### Host Requirements

1. **Provisioning NIC** — must use a driver the inspector ships, and be able to
   PXE-boot.
2. **Target disk controller** — must use a driver the inspector ships.

See [Host hardware](#host-hardware-nics-and-storage) for the list.

## Vendor compatibility

Beskar7 contains no code that branches on the BMC vendor, so any BMC that implements the
operations above to spec is expected to work. That expectation is a design property, not a test
result: the table below lists only hardware where a full run passed. Pilot on a small number of
hosts before you commit a fleet.

### Tested hardware

A full run: claim, PXE boot, inspection, whole-disk write, node `Ready`, and release (wipe and
power off).

| Server | BMC (firmware) | Boot (BIOS) | Boot NIC | Disk | Beskar7 | Inspector |
|---|---|---|---|---|---|---|
| Gigabyte MC13-LE1-000, AMD Ryzen 5 7600X | AMI MegaRAC SP-X (`13.06.16`) | UEFI, AMI Aptio (`R14`), one-time PXE override | Intel X710 10GBASE-T (`i40e`) | NVMe | `v0.15.1` | `v0.7.0` |

Not tested on this hardware: Redfish virtual media.

To add a row, see [Reporting real-hardware results](#reporting-real-hardware-results).

### What has actually been validated

Besides the hardware above, Beskar7's Redfish surface is exercised against three things that
are not physical BMCs:

- **A stateful fake** (`internal/redfishmock`) that emulates Dell/HPE/Lenovo/
  Supermicro/Generic service roots, used for claim → power → boot-override →
  release state-machine tests.
- **The DMTF reference mockup** (`public-rackmount1`, vendored under
  `internal/redfish/testdata/corpus/`), walked by the *real* gofish client to
  catch parsing and link-navigation regressions.
- **sushy-tools** (libvirt-backed Redfish emulator), used for the full
  end-to-end provisioning loop: claim → PXE → inspect → whole-disk write →
  callback → `Ready` node.
  If a libvirt domain names its firmware with a manual `<loader>` instead of
  `firmware='efi'`, the first PXE boot that sets the UEFI mode resets the VM's
  NVRAM: sushy-tools rebuilds the loader and points the VM at a new NVRAM file
  made from its template.

Emulators are faithful to the spec, which is exactly why they cannot surface
the firmware quirks real BMCs have.

### Reported from real hardware

The first field report against a physical BMC was a failure:

- **AMI MegaRAC SP-X** (Redfish `1.15.1`, schema bundle `2022.1`) returns
  `ComputerSystem.OperatingSystem` as a link object — `{"@odata.id": "…"}` —
  which is how Redfish models that property. Every release up to and including
  `v0.7.0` pinned a Redfish client that typed it as a plain string, so **every**
  read through `Systems()` failed with `json: cannot unmarshal object into Go
  struct field .OperatingSystem of type string`, and the `PhysicalHost` went to
  `Error` before inspection could start. Fixed in `v0.8.0`
  ([#218](https://github.com/beskar7/beskar7/issues/218)) by moving to a
  client that treats it as a link; a link-shaped `OperatingSystem` now has a
  regression test. Nothing about this is vendor-specific — any BMC returning the
  property the way the spec describes would have hit it. The same BMC family has
  since passed a full run; see [Tested hardware](#tested-hardware).

### Redfish behaviour the code depends on

- **One-time boot override** — Beskar7 sets `BootSourceOverrideEnabled=Once` and
  relies on firmware to consume it after the provisioning boot. When the BMC
  reports a `BootSourceOverrideMode`, the same `PATCH` sets it to `UEFI`. If the
  BMC refuses that `PATCH`, Beskar7 retries without the mode, and the host boots
  in the mode the BMC has stored. Clearing the override sends both
  `BootSourceOverrideEnabled=Disabled` and `BootSourceOverrideTarget=None`:
  strict implementations such as sushy-tools reject `Disabled` alone.

### Reporting real-hardware results

Validation reports are welcome and are the fastest way to add a row to
[Tested hardware](#tested-hardware). Please
[open an issue](https://github.com/beskar7/beskar7/issues) with the vendor,
BMC model, firmware revision, and what did or did not work.

## Host hardware: NICs and storage

The BMC only powers the host and points it at the network. Everything after
that runs inside the
[inspector](https://github.com/beskar7/beskar7-inspector): it brings up a
NIC to call the controller back, reports the hardware, and writes the OS image to
a disk. It can only use the hardware it ships drivers for.

**Use inspector `v0.3.4` or later on physical servers.** Releases before
`v0.3.3` shipped only the `virtio`, `e1000` and `e1000e` NIC drivers and neither
`nvme` nor `sd_mod`. On most physical servers they found no NIC at all, and SATA,
SAS, RAID and NVMe disks stayed invisible
([beskar7-inspector#54](https://github.com/beskar7/beskar7-inspector/issues/54)).
`v0.3.4` also reports a missing target disk to the controller at once, instead of
leaving the machine to time out (see [When a driver is missing](#when-a-driver-is-missing)).
Your boot server serves its own copy of `vmlinuz` and `initrd.img`, so an
older copy keeps booting until you replace it. Take the new pair from the
[inspector releases](https://github.com/beskar7/beskar7-inspector/releases)
or from the inspector image tagged for the contract version your controller
speaks (see [Upgrading](upgrading.md)).

### Supported drivers

As of inspector `v0.3.4` (the set is unchanged since `v0.3.3`). The authoritative list is the inspector's
[`modules.list`](https://github.com/beskar7/beskar7-inspector/blob/main/modules.list).

| Kind | Families | Drivers |
|---|---|---|
| Storage | SATA (AHCI; legacy Intel PIIX/ICH) | `ahci`, `ata_piix` |
| | NVMe | `nvme` |
| | SAS HBAs and RAID: Broadcom/LSI MegaRAID (Dell PERC and others), SAS2/SAS3 HBAs, SAS4 Tri-Mode; Microchip SmartPQI (HPE Smart Array Gen10+); HPE Smart Array before Gen10; Adaptec | `megaraid_sas`, `mpt3sas`, `mpi3mr`, `smartpqi`, `hpsa`, `aacraid` |
| | Virtual: virtio, VMware PVSCSI | `virtio_blk`, `virtio_scsi`, `vmw_pvscsi` |
| Network | Intel 1/2.5/10/25/40/100GbE | `e1000`, `e1000e`, `igb`, `igc`, `ixgbe`, `i40e`, `ice` |
| | Broadcom NetXtreme, NetXtreme II, NetXtreme-C/E | `tg3`, `bnx2`, `bnx2x`, `bnxt_en` |
| | NVIDIA/Mellanox ConnectX-3 and ConnectX-4+ | `mlx4_en`, `mlx5_core` |
| | Realtek | `r8169` |
| | Marvell/QLogic FastLinQ, Emulex OneConnect, Marvell/Aquantia AQtion, AMD/Solarflare, Chelsio T4–T6, Cisco UCS VIC | `qede`, `be2net`, `atlantic`, `sfc`, `cxgb4`, `enic` |
| | Virtual: virtio, VMware vmxnet3 | `virtio_net`, `vmxnet3` |

SATA, SAS and RAID volumes all appear through `sd_mod`, which ships too. Drivers
that need device firmware (Broadcom, QLogic, and some Realtek, Chelsio and Intel
parts) get it from the image. The firmware's licence texts ship with it, at
`/lib/firmware/LICENSES/` in `initrd.img`.

To check a host before you enroll it, boot any Linux live image on it and run
`lspci -k`. The `Kernel driver in use` line under its NIC and its storage
controller should name a driver from the table.

### What has been validated

The inspector has been boot-tested on QEMU's emulated hardware: NVMe, AHCI, PIIX,
PVSCSI and MegaRAID controllers, and igb, e1000e, e1000, vmxnet3 and virtio NICs.
On physical hardware, only `i40e` (Intel X710) and NVMe have run, on the host in
[Tested hardware](#tested-hardware). The other drivers are the kernel's upstream
drivers and **have not been validated on physical hardware**, and nor has
firmware loading on a real card. Pilot on a few hosts first.

### When a driver is missing

Watch the host's console (the BMC's virtual console or serial-over-LAN). The
inspector logs every step there, and the two failures look like this:

| Missing driver | Host console | What Beskar7 shows |
|---|---|---|
| NIC | `beskar7-inspector: run failed: no network interface found` | No inspection report arrives. The Machine fails with `InspectionTimedOut` after `--inspection-timeout` (10 minutes by default). |
| Storage controller | `beskar7-inspector: run failed: no eligible target disk found` | The inspection report arrives, but the disk is missing from `status.inspectionReport.disks` on the `PhysicalHost`. The Machine fails at once with `DeploymentFailed`, and the host's `status.errorMessage` reads `inspector reported deploy failure: no eligible target disk`. An inspector older than `v0.3.4` reports nothing, so the Machine fails with `DeploymentTimedOut` after `--deployment-timeout` (20 minutes by default). |

On a host with several NICs, a missing driver for the NIC it PXE-booted from
can instead show as `BOOTIF MAC <mac> matched no interface`. When the boot
script passes the host's MAC (`BOOTIF`), the inspector uses only that NIC, even
if another one came up.

Please
[open an inspector issue](https://github.com/beskar7/beskar7-inspector/issues)
with the output of `lspci -nn` and `lspci -k` from the host.

## Compatibility Testing

### Quick Test

Test basic Redfish connectivity. Replace the placeholders with your BMC's details; `curl` prompts for the password, and `-k` is for a self-signed certificate only:

```bash
BMC_IP="192.168.1.100"
BMC_USER="<user>"

# Redfish root
curl -k -u "${BMC_USER}" "https://${BMC_IP}/redfish/v1/" | jq

# Systems collection: note the @odata.id of the first system
curl -k -u "${BMC_USER}" "https://${BMC_IP}/redfish/v1/Systems" | jq

# Power state and boot targets of that system (replace <system-path>, for example /redfish/v1/Systems/1)
curl -k -u "${BMC_USER}" "https://${BMC_IP}<system-path>" | \
  jq '{PowerState, Targets: .Boot."BootSourceOverrideTarget@Redfish.AllowableValues"}'
```

`Targets` should include `"Pxe"`. These checks show that the BMC answers; the Full Test below shows whether Beskar7 can drive it.

### Full Test

Create a test PhysicalHost:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: test-bmc-creds
  namespace: default
  annotations:
    # The only BMC addresses these credentials may be sent to.
    beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses: "192.168.1.100"
    # Required because the host below sets insecureSkipVerify: true.
    beskar7.infrastructure.cluster.x-k8s.io/bmc-insecure-transport: "true"
stringData:
  username: "admin"
  password: "your-password"
---
apiVersion: infrastructure.cluster.x-k8s.io/v1beta2
kind: PhysicalHost
metadata:
  name: test-server
  namespace: default
spec:
  redfishConnection:
    address: "https://192.168.1.100"
    credentialsSecretRef: "test-bmc-creds"
    insecureSkipVerify: true  # Only for testing!
```

Monitor the status:

```bash
kubectl apply -f test-physicalhost.yaml

# Watch status
kubectl get physicalhost test-server -w

# Expected: Should transition to Available
# NAME          STATE       READY
# test-server   Available   true
```

If it becomes `Available`, the BMC side is compatible. Whether the inspector can
drive the host's NIC and disks shows at its first inspection — see
[Host hardware](#host-hardware-nics-and-storage).

## Known Limitations

### Redfish API Must Be Enabled

Some BMCs ship with Redfish disabled. Enable the Redfish service in the BMC's network or API settings; where that is depends on the vendor.

### PXE Boot Must Be Enabled

Ensure PXE/network boot is enabled in BIOS:

1. Enter BIOS setup
2. Navigate to boot configuration
3. Enable "Network Boot" or "PXE Boot"
4. Set network boot in boot order
5. Save and exit

### Firewall Considerations

**BMC Firewall:**
- The port in `spec.redfishConnection.address` (443 unless the address names another) must be open for Redfish
- Allow traffic from Kubernetes nodes

**Server Firewall:**
- DHCP (ports 67/68) for PXE boot
- HTTP (port 80) for boot scripts and images

## Troubleshooting

See [Troubleshooting](troubleshooting.md): [PhysicalHost never reaches Available](troubleshooting.md#4-physicalhost-never-reaches-available), [Power Operations Fail](troubleshooting.md#8-power-operations-fail) and [Inspection Phase Stuck](troubleshooting.md#5-inspection-phase-stuck-in-pending-or-booting).

To check whether the BMC offers a PXE boot override, the `Targets` output of the Quick Test must include `"Pxe"`. If it does not, the BMC does not support the override Beskar7 needs; if it does, check that the NIC is enabled in the firmware and network boot is in the boot order.

## Reporting Issues

If your hardware doesn't work with Beskar7, please report it!

**Include:**

1. **Hardware Info:**
   - Vendor and model
   - BMC type and version
   - BIOS version

2. **Redfish Info:**
   ```bash
   curl -k -u <user> https://<bmc-address>/redfish/v1/ | jq
   ```

3. **Error Details:**
   - Controller logs
   - PhysicalHost status
   - Error messages

4. **What Doesn't Work:**
   - Enrollment?
   - Power management?
   - Boot source setting?

Submit to: https://github.com/beskar7/beskar7/issues

## Feature Support Matrix

| Feature | What Beskar7 does |
|---------|-------------------|
| **Power control** | `ComputerSystem.Reset` with `On`, `GracefulShutdown`, `ForceOff` or `ForceRestart` |
| **Power status** | Reads the system's `PowerState` |
| **Set PXE boot** | Sets `Boot.BootSourceOverrideTarget = Pxe` with `BootSourceOverrideEnabled = Once`, and `BootSourceOverrideMode = UEFI` when the BMC reports a mode. Retries without the mode if the BMC refuses it |
| **Clear boot override** | Sets `BootSourceOverrideEnabled = Disabled` and `BootSourceOverrideTarget = None` |
| **System info** | Reads manufacturer, model and serial from the system |
| **Network info** | Reads `EthernetInterfaces`, falling back to `NetworkInterfaces` |

No vendor-specific handling is needed, because Beskar7 uses only these standard
operations. Whether a given BMC *implements* them correctly is a firmware
question — see "What has actually been validated" above.

## FAQ

**Q: Do I need vendor-specific configuration?**
A: No — Beskar7 uses the same code path on every vendor, with no vendor-specific branches.

**Q: Do I need to update BMC firmware?**
A: Not required by Beskar7. Pilot on a few hosts; a firmware update is the first thing to try if a BMC misbehaves.

**Q: What if my BMC doesn't support Redfish?**
A: Beskar7 won't work. Consider BMC firmware update or hardware upgrade.

**Q: Can I use IPMI instead of Redfish?**
A: No. Beskar7 drives the BMC only through Redfish.

**Q: Does Beskar7 support Legacy BIOS boot?**
A: No. When the BMC reports a `BootSourceOverrideMode`, Beskar7 sets the one-time PXE boot to `UEFI`, whatever mode the BMC has stored. If the BMC refuses the mode, the host boots in the stored one. The DHCP examples in the [iPXE Setup Guide](ipxe-setup.md) are written for UEFI, and nothing in this repository has been validated on legacy BIOS hosts.

**Q: What about ARM servers?**
A: Not supported. The inspector is an `x86_64-unknown-linux-musl` binary, and the iPXE setup examples cover x86_64 UEFI.

## Production Checklist

Before deploying to production:

- [ ] BMC firmware up to date
- [ ] Redfish API enabled
- [ ] Network boot enabled in BIOS
- [ ] Network boot in boot order (first position)
- [ ] BMC accessible from Kubernetes cluster
- [ ] Firewall rules configured
- [ ] BMC user accounts configured with proper permissions
- [ ] Each host's provisioning NIC and disk controller use a driver the
      inspector ships (see [Host hardware](#host-hardware-nics-and-storage))
- [ ] Test PhysicalHost enrollment successful
- [ ] Test power operations work
- [ ] Test PXE boot works

## Next Steps

After verifying hardware compatibility:

1. Set up iPXE infrastructure - See [iPXE Setup Guide](ipxe-setup.md)
2. Deploy inspector image (`v0.3.4` or later for physical servers) - See [beskar7-inspector](https://github.com/beskar7/beskar7-inspector)
3. Register hosts - See [examples](../examples/)
4. Start provisioning - See [README](../README.md)

---

**The design goal:** one code path for every Redfish BMC, with no vendor-specific code.
