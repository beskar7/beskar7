# iPXE Infrastructure Setup for Beskar7

> **Audience:** Operators

This guide explains how to set up the iPXE boot infrastructure required for
Beskar7's network provisioning workflow under contract v4. Read it alongside
`docs/inspector-contract.md`, which is the authoritative specification for every
wire-protocol detail referenced here.

## Overview

Beskar7 provisions bare-metal hosts in two steps:

1. The **Beskar7 controller** mints a per-host boot nonce and bearer token when a
   `Beskar7Machine` claims a `PhysicalHost`, then instructs the BMC to PXE-boot the
   host via Redfish.
2. The **operator's boot infrastructure** intercepts the host's PXE request and
   chainloads a first-stage iPXE script that fetches the controller's rendered
   per-host boot parameters. The controller's `/boot` endpoint consumes the nonce
   and returns a complete iPXE script that boots the inspection image.

The inspection image (`beskar7-inspector`) is a single **static Rust
`x86_64-unknown-linux-musl` binary** used directly as the initramfs `/init` — there
is no shell, no Alpine userland, and no external tools. It probes hardware, POSTs
a report to the controller, fetches the CAPI bootstrap user-data, streams the
Kairos whole-disk image to the target disk (verifying its SHA-256 digest), and
reboots the host into the provisioned OS.

To provide this infrastructure you need:

1. **DHCP server** — directs hosts to boot from the network and points iPXE at your
   boot server
2. **Boot server** — serves `vmlinuz` and `initrd.img` over HTTPS; also runs the
   dynamic boot service that resolves MAC → nonce URL and emits the first-stage
   chainload script
3. **OS image server** — hosts the Kairos whole-disk raw image served at
   `Beskar7Machine.Spec.TargetImageURL`

```
  Host          DHCP          Boot server           Beskar7 controller
  BMC    ─────► DHCP/TFTP     (operator-run)        (management cluster)
                              ▲                      ▲
  Host NIC ──► iPXE boot ──► first-stage  ─HTTPS──► GET /api/v1/boot/
                              chainload              /{ns}/{host}/{nonce}
                              |
                              └── kernel: https://<boot-server>/inspector/vmlinuz
                              └── initrd: https://<boot-server>/inspector/initrd.img
                                         │
                                         ▼
                              beskar7-inspector (PID 1)
                              Phase 1: probe → POST /inspection → 202
                              Phase 2: GET /bootstrap → write image → reboot
```

## Boot flow in detail

Understanding the flow is essential before configuring any component.

### Step 1: controller mints secrets and PXE-boots the host

When `Beskar7MachineReconciler` claims a `PhysicalHost`, `triggerInspection`:

1. Mints a **bearer token** (32-byte random, 60-minute lifetime) into the Secret
   `<hostName>-bootstrap-token`, data key `plaintext-token`, with its expiry
   under `token-expires-at`. Once the host is `Ready`, or the `Beskar7Machine`
   has failed terminally, the controller brings that expiry forward to 5 minutes
   later, which covers the inspector's retries of its last callback.
2. Mints a **boot nonce** (256-bit random, ~10-minute lifetime) into the same
   Secret, data key `plaintext-boot-nonce`, with its expiry under
   `boot-nonce-expires-at`.
3. Records, under `consumer`, the name of the `Beskar7Machine` that minted them.
   The controller accepts the token and the nonce only while the host's
   `ConsumerRef` names that machine, only before the expiries in the Secret, and
   only from a Secret the `PhysicalHost` owns (its controller owner reference).
   Do not create this Secret yourself: the controller refuses to use or take over
   one it did not create, and the `Beskar7Machine` reports
   `BootstrapCredentialsConflict` until you delete it.
4. Instructs the BMC (via Redfish) to set the boot source to PXE and power on.

The Secret is the only place the controller checks these credentials against.
`PhysicalHost.Status.Bootstrap.{TokenHash,BootNonceHash}` and their expiries
mirror it for operators; editing them changes nothing about what the controller
accepts. Treat read access to the Secret as read access to the host's bootstrap
data, and restrict it accordingly.

The nonce is **single-use**: the controller's `/boot` handler consumes it on the
first successful fetch, records the client address that fetched it, and never
un-consumes it. After that it serves the same script again only to that address
and only for 2 minutes, so the host's own chainload retry works and a nonce
anyone else saw does not. A fresh nonce is minted on every re-provision attempt.
Because the TTL is ~10 minutes and a host that fails to chainload in that window
needs another provision cycle anyway, your boot service MUST read the nonce
**fresh from the Secret on every boot request** — a static iPXE file cannot
hard-code it.

The client address is the one `/boot` rate-limits on: the connection's peer, or
the right-most `X-Forwarded-For` entry that is not a trusted proxy when the peer
is listed in `--trusted-proxies` (`callback.trustedProxies` in the chart). If a
proxy or a SNAT in front of the callback Service hides the hosts' addresses
without being listed there, every host shares one address: retries still work,
but the re-serve rule can no longer tell a host from its neighbours.

### Step 2: operator boot service resolves MAC → nonce URL

Your boot infrastructure runs a **dynamic boot service** (the reference in
[`examples/boot-service`](../examples/boot-service/README.md), or your own) that, for
each PXE-booting host:

1. Receives the host's NIC MAC address from the iPXE `${net0/mac}` variable,
   passed as a `?mac=` query parameter. iPXE expands `${net0/mac}` inside a
   script it runs, not in the filename a DHCP server hands out, so the first
   request, straight from DHCP, carries no `?mac=`. Answer it with a script that
   chains back to the boot service with `?mac=${net0/mac}`; the second request
   carries the MAC.
2. Maps that MAC to the corresponding `PhysicalHost` namespace and name using a
   mapping you maintain (e.g. a YAML/database keyed by MAC that you update when
   hosts are enrolled).
3. Reads the host's **current boot nonce** plaintext from the Kubernetes Secret
   `<hostName>-bootstrap-token`, data key `plaintext-boot-nonce`.
4. Emits a first-stage iPXE script that **chainloads**:

   ```
   https://<beskar7.api>/api/v1/boot/<namespace>/<hostName>/<nonce>?mac=${net0/mac}
   ```

The `?mac=${net0/mac}` query parameter lets the `/boot` endpoint render the
`BOOTIF` kernel parameter for multi-NIC hosts. It is optional; single-NIC hosts
work without it.

This chainload URL MUST be HTTPS. The nonce is a capability: possession of it
authorizes one fetch of the bearer token and boot parameters. Serving it over
plain HTTP exposes it to a network attacker before it is consumed (see §8 of
`docs/inspector-contract.md`).

The MAC does not authenticate anything. Hosts broadcast it on the provisioning
network, so anything there can ask your boot service for another host's nonce
URL, fetch `/boot` before that host does, and get its bearer token. The same
holds for any other identifier you key the lookup on, such as the SMBIOS UUID.
Your boot service sits inside the trust boundary, so the provisioning network
must be trusted: anything on it that can reach the boot service and `:8082`
while a host boots can take that host's token. Keep tenant workloads off it:
either provisioned nodes leave it (a separate NIC or VLAN), or you accept that
one node on it can race another's boot.

### Step 3: controller renders the complete per-host iPXE script

The controller's `/boot` handler (`GET /api/v1/boot/{namespace}/{hostName}/{nonce}`)
does not require a bearer token — the nonce IS the authorization. On a valid,
unconsumed, in-TTL nonce:

1. Marks the nonce consumed (optimistic-locked, single-use), recording the client
   address. A retry from that address within 2 minutes gets the same script; any
   other fetch of the consumed nonce gets the same `404` as a wrong one.
2. Reads the bearer token plaintext from the `<hostName>-bootstrap-token` Secret.
3. Returns a complete iPXE script (`Content-Type: text/plain`) that boots the
   inspection image with all required parameters on the kernel cmdline.

The operator does NOT hand-render any `beskar7.*` kernel parameters. The controller
renders them all. The script the controller returns looks like:

```ipxe
#!ipxe
kernel {InspectionImageURL}/vmlinuz beskar7.api={api} beskar7.namespace={ns} beskar7.host={host} beskar7.token={token} beskar7.target={target} beskar7.target-digest={digest} beskar7.provider-id={providerID} (beskar7.ca={base64CA} or beskar7.ca-der={derCA}) [beskar7.disk={disk} or beskar7.disk-*=...] [beskar7.ip={ip}] [BOOTIF={01-mac}] loglevel=5 [console={c} ...]
initrd {InspectionImageURL}/initrd.img
boot
```

`beskar7.ca-der` replaces `beskar7.ca` when the line would be too long (see
[Keep the callback CA small](#keep-the-callback-ca-small)),
`beskar7.disk` renders when `Beskar7Machine.Spec.TargetDisk` is set, the
`beskar7.disk-*` parameters when `Spec.HardwareRequirements.TargetDisk` is,
`beskar7.ip` when `Spec.StaticIP` is set, `BOOTIF` when the request carries a
valid `?mac=`, and `loglevel=5` always. Each `console=` comes from an entry of
`PhysicalHost.Spec.Inspector.Console`; set it to see the boot on a serial
console, for example `ttyS0,115200n8`. An invalid `staticIP`, `targetDisk` or
console value fails the render (see
[`/boot` returns 404](#boot-returns-404)); only a malformed `?mac=` is dropped.

The `{InspectionImageURL}` is `Beskar7Machine.Spec.InspectionImageURL` — the base
URL of your boot server's `vmlinuz` and `initrd.img`. Serve them over HTTPS: a
plain-HTTP kernel or initrd fetch is an OS-image MITM vector. The controller does
not enforce this; it accepts any `http://` or `https://` URL with a host.

### Step 4: inspector boots as PID 1

The inspector runs in two phases (see `docs/inspector-contract.md` §9):

- **Phase 1** (always): probe hardware, POST report to `/api/v1/inspection`, wait
  for `202 Accepted`. The controller advances the host to `StateDeploying`.
- **Phase 2** (when bootstrap data is ready): GET `/api/v1/bootstrap`, stream the
  Kairos whole-disk raw image to the target disk (verifying its SHA-256), inject
  the per-host cloud-config into `COS_OEM`, POST the provisioned-complete callback
  to `/api/v1/provisioned` (202 required), then reboot into the provisioned OS.
  The controller sets `Beskar7Machine.Spec.ProviderID` + `Status.Ready` +
  `Status.Initialization.Provisioned` only after receiving the provisioned
  callback — not at inspection completion.

Both callback requests are over verified TLS, using the CA delivered inline via
`beskar7.ca`. The target image download (via `beskar7.target`) MAY be plain HTTP
because its integrity and authenticity come entirely from `beskar7.target-digest`
— see §8.1 of `docs/inspector-contract.md` for the exact trust model.

## Prerequisites and address requirements

### `beskar7.api` must be externally reachable

`beskar7.api` is the base URL of the controller's callback server. It MUST be
reachable from bare-metal hosts on the provisioning network — it cannot be a
cluster-internal name. The controller renders `--bootstrap-url-base` into
`beskar7.api` verbatim, and an **IP-literal** is strongly recommended (e.g.
`https://192.0.2.10:8082`). The inspector takes its resolver from the DHCP
option-6 servers, so a hostname works only when your DHCP server supplies a DNS
server that resolves it at the time the inspector runs; with none offered, the
report POST fails (§8.2 of `docs/inspector-contract.md`).

Set `--bootstrap-url-base` on the controller to the externally-routable address
and ensure the serving certificate has a SAN covering it. The default
(`https://capb7-controller-manager.capb7-system.svc:8082`) is cluster-internal
and unreachable from bare metal — the manager logs a warning at startup when it
detects a `.svc` name.

Common exposure options:

- **LoadBalancer service**: set `callback.service.type: LoadBalancer` in the chart; the
  controller pod's Service on port 8082 gets a cloud-provider IP.
- **NodePort**: expose 8082 as a NodePort and use a worker-node IP or a keepalived
  VIP in `--bootstrap-url-base`.
- **Ingress / reverse proxy**: use a TLS-passthrough ingress on port 8082. The
  controller speaks TLS natively; SNI passthrough is simpler than termination +
  re-encryption.

#### Management cluster off the provisioning network: a callback-only instance

Sometimes none of those options exist: the management cluster has no interface
on the provisioning network, so nothing it can expose — Service, NodePort or
Ingress — is reachable while a host PXE-boots. The answer is a second copy of
the manager on a machine that *is* on that network (the boot server is the
natural place), started with `--controllers=none`. It serves the callback
endpoints and the health probes and registers **no reconciler and no webhook**;
the in-cluster manager keeps doing all the reconciling. A deployment starts only
after the in-cluster manager has checked the inspection report, so while that
manager is down, `/bootstrap` answers `404` here and the inspector waits.

The binary is `manager` (`make build` writes `bin/manager`; the container image's
entrypoint is `/manager`).

```bash
manager \
  --controllers=none \
  --kubeconfig=/etc/beskar7/kubeconfig \
  --watch-namespaces=b7e2e \
  --bootstrap-url-base=https://192.0.2.10:8082 \
  --inspection-cert-dir=/etc/beskar7/serving-certs \
  --metrics-bind-address=0
```

What the instance needs:

- **An identity of its own that holds only what the callbacks use.** Do not
  give it the manager's ServiceAccount: that one can create, change and delete
  Secrets (in every namespace, in the default install), and this process sits
  on the provisioning network. `config/rbac/callback-only`, which the default
  install does not include, ships a ServiceAccount, `capb7-callback` in
  `capb7-system`, and a namespaced Role and RoleBinding granting it exactly
  what the handlers do: read PhysicalHosts, Beskar7Machines, Machines and
  ConfigMaps through the manager's cache (so with `list` and `watch`); `get`
  Secrets, which the instance reads live, one at a time, by name, and never
  lists or watches; create and update the inspection-result ConfigMap; patch
  PhysicalHosts (the request annotations) and `physicalhosts/status` (the
  `/boot` nonce consume); and update `physicalhosts/finalizers`, which only
  clusters running the `OwnerReferencesPermissionEnforcement` admission plugin
  check. Apply the ServiceAccount once and the Role in every namespace
  `--watch-namespaces` lists, from a checkout of this repository at the release
  tag you run:

  ```bash
  kubectl apply -k config/rbac/callback-only
  kubectl apply -n b7e2e -k config/rbac/callback-only/watched-namespace
  ```

  `--namespace=<ns>` is the single-namespace form of `--watch-namespaces` (the flag the Cluster API provider
  contract requires) and is mutually exclusive with it.

  `--watch-namespaces` is required with this RBAC: without it the instance's
  cache lists cluster-wide, which the Role does not allow, and it never becomes
  ready. Bind it only where hosts live. Even so, the identity can read a
  Secret in those namespaces whenever it knows the name (CAPI keeps each
  cluster's CA and kubeconfig Secrets there, named after the cluster) and patch
  any PhysicalHost, so guard its kubeconfig like the cluster credential it is.
  It cannot list or watch Secrets, so it cannot enumerate them, and the instance
  holds none in memory. An instance older than this behaviour caches Secrets and
  needs `list` and `watch` on them: upgrade the instance before you apply this
  Role ([Upgrading](upgrading.md#2-a-callback-only-instance-reads-secrets-live-upgrade-it-before-its-role)).
- **A kubeconfig for that ServiceAccount.** A token from `kubectl create token`
  expires (`--duration`, capped by the API server's
  `--service-account-max-token-expiration`). Write it to a file, point the
  kubeconfig's `users[].user.tokenFile` at that file, and refresh the file
  before it expires: client-go re-reads it, so the instance needs no restart.

  ```bash
  kubectl -n capb7-system create token capb7-callback --duration=24h > /etc/beskar7/token
  ```

  `--kubeconfig` (or `KUBECONFIG`) points at the kubeconfig.
- **`tls.crt`, `tls.key` and `ca.crt` in `--inspection-cert-dir`** with a SAN
  covering the address in `--bootstrap-url-base`. Hosts only ever talk to this
  instance, so only this certificate matters to the inspector. If you add the
  address to `callback.externalIPs` / `callback.externalNames` in the chart, the
  serving-cert Secret it issues covers it and can be copied out as-is. When it
  renews, copy it over again: new connections get the new certificate, and
  `/boot` hands out the new `ca.crt`, without a restart. Replace the three
  files together (for example, write them to a new directory and repoint a
  symlink at it), so a host is not handed a CA that does not match the
  certificate it is then shown.
- **The same `--bootstrap-url-base` on both instances.** The in-cluster
  controller writes it into `PhysicalHost.Status.Bootstrap.URL` and the
  callback-only instance renders it into `beskar7.api=` on the `/boot` response;
  set `bootstrap.urlBase` in the chart to the callback-only instance's address.
- **`--watch-namespaces` covering every namespace hosts live in**: the
  in-cluster manager's list, or, if that one watches all namespaces, the
  namespaces your PhysicalHosts are in. Each needs the Role above.

Leader election is off in this mode without being asked (there is nothing to
lead, and a callback-only instance holding the lease would idle the real
controller); passing `--leader-elect=true` or `--enable-webhook=true` alongside
`--controllers=none` is rejected at startup.

Do **not** run the second copy with every controller. Two full managers race for
host claims, and when their `--bootstrap-url-base` values differ each keeps
rewriting `PhysicalHost.Status.Bootstrap.URL` to its own value — the symptom is
a storm of `the object has been modified` reconcile errors ([Troubleshooting §14](troubleshooting.md#14-reconcile-errors-storm-with-the-object-has-been-modified-two-full-managers-share-a-namespace)).

#### Preserve the client address, or the rate limiter will bite

`/boot` is rate-limited per source address (1 r/s, burst 5). Every option above
can hide the real client behind a single address, and then **all** your hosts
share one bucket — a fleet powering on together, after a DC power event say,
then serves a handful of hosts per second while the rest retry. It degrades
rather than fails, because iPXE retries, but boots crawl. The same address is
the one a consumed nonce stays bound to for its 2-minute retry window (Step 1),
so hiding it also lets any host behind that address re-fetch another host's
consumed nonce within the window.

Two ways to avoid it, in order of preference:

1. **Preserve the source IP.** For a LoadBalancer or NodePort Service, set
   `callback.service.externalTrafficPolicy: Local`. Kubernetes defaults to
   `Cluster`, which SNATs the client to a node address. With `Local` the real
   host IP survives and each host gets its own bucket. The trade-off is that
   only nodes running the controller Pod accept traffic, so the load balancer
   must health-check accordingly.

2. **Declare your proxies.** If you cannot use `Local` — an ingress or an L4
   proxy without PROXY protocol — list the hops in `callback.trustedProxies`
   (rendered into `--trusted-proxies`), as CIDRs or bare IPs:

   ```yaml
   callback:
     trustedProxies:
       - 10.0.0.0/8
   ```

   The handler then reads the client address from `X-Forwarded-For`, taking the
   right-most entry that is not itself a trusted proxy.

`X-Forwarded-For` is **ignored by default**, and that is deliberate: `/boot` has
no bearer gate, so believing a client-settable header would let one caller mint
unlimited rate-limit buckets and neutralise the limiter. Only list hops you
control — anything you trust can attribute a request to any address it likes.

### HTTPS everywhere on the boot path

| Hop | Required | Reason |
|---|---|---|
| Chainload URL (`https://<api>/api/v1/boot/.../{nonce}`) | HTTPS mandatory | The nonce is in the URL; plain HTTP leaks it to an attacker before it is consumed |
| Kernel (`vmlinuz`) and initrd (`initrd.img`) fetches | HTTPS strongly recommended | Plain HTTP allows OS-image MITM; the controller accepts an `http://` `InspectionImageURL` but does not enforce HTTPS |
| Target OS image (`beskar7.target`) | HTTP or HTTPS | Integrity comes from `beskar7.target-digest`; TLS is not the trust anchor here |
| Callback (`/inspection`, `/bootstrap`, `/network-data`, `/provisioned`, `/provision-failed`, `/cleaned`, `/clean-failed`) | HTTPS mandatory | The bootstrap endpoint returns the cluster join secret; the other callbacks are bearer-gated (`/cleaned` and `/clean-failed` by the cleaning run's token). The manager serves only HTTPS here |

---

## Quick Setup (dnsmasq + nginx)

For a test environment, you can run everything on one server. Replace
`192.168.1.10` and `192.0.2.10:8082` with your actual addresses throughout.

```bash
# Install required packages
sudo apt update
sudo apt install -y dnsmasq nginx

# Configure dnsmasq for DHCP + TFTP + iPXE chainload
sudo tee /etc/dnsmasq.conf << 'EOF'
# DHCP configuration
interface=eth0
dhcp-range=192.168.1.100,192.168.1.200,12h
dhcp-option=3,192.168.1.1  # Gateway
dhcp-option=6,8.8.8.8      # DNS

# Stage 1: UEFI firmware PXE cannot fetch HTTPS, so it loads iPXE over TFTP.
dhcp-match=set:efi-x86_64,option:client-arch,7
dhcp-userclass=set:ipxe,iPXE
dhcp-boot=tag:efi-x86_64,tag:!ipxe,ipxe.efi

# Stage 2: iPXE asks your dynamic boot service (see "Dynamic Boot Service" below).
# The boot service resolves MAC -> nonce URL and emits the per-host first-stage script.
# This hop MUST be HTTPS: the script the boot service returns embeds the nonce-bearing
# /boot URL in its body, so a plain-HTTP response would leak the nonce to a network attacker.
dhcp-boot=tag:ipxe,https://boot-server.example.com:8443/ipxe/chain

# TFTP serves ipxe.efi to firmware PXE clients
enable-tftp
tftp-root=/var/lib/tftpboot
EOF

# Fetch iPXE for stage 1 (UEFI x86_64)
sudo mkdir -p /var/lib/tftpboot
sudo curl -fsSLo /var/lib/tftpboot/ipxe.efi https://boot.ipxe.org/x86_64-efi/ipxe.efi

# Configure nginx (HTTPS — required for the chainload/kernel/initrd path)
# Replace the certificate paths with your actual certificate.
sudo tee /etc/nginx/sites-available/beskar7-boot << 'EOF'
server {
    listen 443 ssl http2;
    server_name boot-server.example.com;
    ssl_certificate     /etc/ssl/boot-server/tls.crt;
    ssl_certificate_key /etc/ssl/boot-server/tls.key;

    root /var/www/boot;

    # Enable directory listing for debugging
    autoindex on;

    # The dynamic boot service (examples/boot-service) listens on its own port, 8443
    # here, and serves the first-stage chainload over HTTPS itself.

    # Inspector boot artifacts (vmlinuz + initrd.img)
    location /inspector/ {
        default_type application/octet-stream;
        add_header Cache-Control "no-cache";
    }

    # OS images (plain HTTP is acceptable here; integrity comes from TargetImageDigest)
    # You may serve OS images on a separate plain-HTTP server if preferred.
    location /images/ {
        client_max_body_size 50G;
    }

    access_log /var/log/nginx/boot-access.log;
    error_log /var/log/nginx/boot-error.log;
}
EOF

sudo ln -s /etc/nginx/sites-available/beskar7-boot /etc/nginx/sites-enabled/
sudo rm -f /etc/nginx/sites-enabled/default

# Create directory structure
sudo mkdir -p /var/www/boot/{inspector,images}
sudo mkdir -p /var/lib/tftpboot

# Restart services
sudo systemctl restart dnsmasq
sudo systemctl restart nginx
```

---

## Detailed Setup

### 1. DHCP Server Configuration

#### Option A: dnsmasq (Recommended for Simple Setups)

```bash
# Install
sudo apt install dnsmasq

# Configure
cat > /etc/dnsmasq.conf << 'EOF'
# Basic DHCP
interface=eth0
dhcp-range=192.168.1.100,192.168.1.200,12h
dhcp-option=option:router,192.168.1.1
dhcp-option=option:dns-server,8.8.8.8

# Match client architecture and whether the client already runs iPXE
dhcp-match=set:efi-x86_64,option:client-arch,7
dhcp-userclass=set:ipxe,iPXE

# Stage 1: firmware PXE loads iPXE over TFTP (it cannot fetch HTTPS)
enable-tftp
tftp-root=/var/lib/tftpboot
dhcp-boot=tag:efi-x86_64,tag:!ipxe,ipxe.efi

# Stage 2: iPXE asks the dynamic boot service (HTTPS required for nonce-bearing next hop)
dhcp-boot=tag:ipxe,https://boot-server.example.com:8443/ipxe/chain

# Logging
log-dhcp
EOF

sudo mkdir -p /var/lib/tftpboot
sudo curl -fsSLo /var/lib/tftpboot/ipxe.efi https://boot.ipxe.org/x86_64-efi/ipxe.efi
sudo systemctl enable dnsmasq
sudo systemctl restart dnsmasq
```

Why two stages. Firmware PXE can fetch only over TFTP, so it cannot load an
HTTPS URL from a DHCP filename; and iPXE does not expand `${net0/mac}` in a DHCP
filename, so the first request to the boot service arrives without a MAC (see
[Dynamic Boot Service](#3-dynamic-boot-service)). The host therefore first loads
`ipxe.efi`, and iPXE, which identifies itself with user class `iPXE`, then gets
the HTTPS boot-service URL.

- iPXE fetches the boot service and the controller's `/boot` over HTTPS, and
  trusts only publicly trusted CAs unless it is built with `TRUST=`. Give both
  publicly trusted certificates, or [build iPXE](https://ipxe.org/crypto) with
  the CAs of both (see [HTTPS/TLS for Boot Server](#httpstls-for-boot-server)).
- If your hosts' NICs already run iPXE, skip stage 1: drop the `ipxe.efi` line
  and serve the HTTPS URL to every client.
- BIOS clients need a BIOS iPXE build (`undionly.kpxe`) in place of `ipxe.efi`.

#### Option B: ISC DHCP Server (Enterprise)

```bash
# Install
sudo apt install isc-dhcp-server

# Configure
cat > /etc/dhcp/dhcpd.conf << 'EOF'
option space ipxe;
option ipxe-encap-opts code 175 = encapsulate ipxe;
option ipxe.priority code 1 = signed integer 8;
option ipxe.keep-san code 8 = unsigned integer 8;
option ipxe.skip-san-boot code 9 = unsigned integer 8;
option ipxe.syslogs code 85 = string;
option ipxe.cert code 91 = string;
option ipxe.privkey code 92 = string;
option ipxe.crosscert code 93 = string;
option ipxe.no-pxedhcp code 176 = unsigned integer 8;
option ipxe.bus-id code 177 = string;
option ipxe.san-filename code 188 = string;
option ipxe.bios-drive code 189 = unsigned integer 8;
option ipxe.username code 190 = string;
option ipxe.password code 191 = string;
option ipxe.reverse-username code 192 = string;
option ipxe.reverse-password code 193 = string;
option ipxe.version code 235 = string;
option iscsi-initiator-iqn code 203 = string;
option ipxe.pxeext code 16 = unsigned integer 8;
option ipxe.iscsi code 17 = unsigned integer 8;
option ipxe.aoe code 18 = unsigned integer 8;
option ipxe.http code 19 = unsigned integer 8;
option ipxe.https code 20 = unsigned integer 8;
option ipxe.tftp code 21 = unsigned integer 8;
option ipxe.ftp code 22 = unsigned integer 8;
option ipxe.dns code 23 = unsigned integer 8;
option ipxe.bzimage code 24 = unsigned integer 8;
option ipxe.multiboot code 25 = unsigned integer 8;
option ipxe.slam code 26 = unsigned integer 8;
option ipxe.srp code 27 = unsigned integer 8;
option ipxe.nbi code 32 = unsigned integer 8;
option ipxe.pxe code 33 = unsigned integer 8;
option ipxe.elf code 34 = unsigned integer 8;
option ipxe.comboot code 35 = unsigned integer 8;
option ipxe.efi code 36 = unsigned integer 8;
option ipxe.fcoe code 37 = unsigned integer 8;
option ipxe.vlan code 38 = unsigned integer 8;
option ipxe.menu code 39 = unsigned integer 8;
option ipxe.sdi code 40 = unsigned integer 8;
option ipxe.nfs code 41 = unsigned integer 8;

subnet 192.168.1.0 netmask 255.255.255.0 {
    range 192.168.1.100 192.168.1.200;
    option routers 192.168.1.1;
    option domain-name-servers 8.8.8.8;
    next-server 192.168.1.10;   # the TFTP server that holds ipxe.efi

    class "pxeclients" {
        match if substring (option vendor-class-identifier, 0, 9) = "PXEClient";
        if exists user-class and option user-class = "iPXE" {
            # Stage 2: iPXE asks the dynamic boot service (HTTPS).
            filename "https://boot-server.example.com:8443/ipxe/chain";
        } elsif option architecture-type = 00:07 {
            # Stage 1: UEFI firmware PXE (Architecture 7 = x86_64 UEFI) loads
            # iPXE over TFTP; it cannot fetch HTTPS.
            filename "ipxe.efi";
        }
    }
}
EOF

sudo systemctl enable isc-dhcp-server
sudo systemctl restart isc-dhcp-server
```

ISC DHCP does not serve TFTP. Run a TFTP server on `next-server` with `ipxe.efi`
in its root, and see the notes under Option A on iPXE trusting only public CAs
and on skipping stage 1 when your NICs already run iPXE.

### 2. HTTP Server Configuration

The boot server must serve `vmlinuz` and `initrd.img` over HTTPS. The target OS
image may be on the same server or a separate one and may use plain HTTP (integrity
comes from `beskar7.target-digest`, not transport security).

#### Option A: nginx (Recommended)

```bash
# Install
sudo apt install nginx

# Create configuration
# Replace certificate paths and server_name with your actual values.
cat > /etc/nginx/sites-available/beskar7 << 'EOF'
server {
    listen 443 ssl http2;
    server_name boot-server.example.com;
    ssl_certificate     /etc/ssl/boot-server/tls.crt;
    ssl_certificate_key /etc/ssl/boot-server/tls.key;

    root /var/www/boot;
    autoindex on;

    # Inspector boot artifacts — served over HTTPS (required for kernel/initrd)
    location /inspector/ {
        default_type application/octet-stream;
        add_header Cache-Control "no-cache";
    }

    # OS images — plain HTTP is acceptable here; integrity comes from
    # Beskar7Machine.Spec.TargetImageDigest, not TLS.
    location /images/ {
        client_max_body_size 50G;
        send_timeout 600s;
    }

    # The dynamic boot service (examples/boot-service) listens on its own port
    # and serves the first-stage chainload over HTTPS itself.

    access_log /var/log/nginx/boot-access.log combined;
    error_log /var/log/nginx/boot-error.log warn;
}
EOF

sudo ln -s /etc/nginx/sites-available/beskar7 /etc/nginx/sites-enabled/
sudo nginx -t
sudo systemctl reload nginx
```

#### Option B: Apache

```bash
# Install
sudo apt install apache2

# Create configuration
cat > /etc/apache2/sites-available/beskar7.conf << 'EOF'
<VirtualHost *:443>
    ServerName boot-server.example.com
    DocumentRoot /var/www/boot

    SSLEngine on
    SSLCertificateFile    /etc/ssl/boot-server/tls.crt
    SSLCertificateKeyFile /etc/ssl/boot-server/tls.key

    <Directory /var/www/boot>
        Options +Indexes +FollowSymLinks
        AllowOverride None
        Require all granted
    </Directory>

    # OS images
    LimitRequestBody 53687091200

    ErrorLog ${APACHE_LOG_DIR}/boot-error.log
    CustomLog ${APACHE_LOG_DIR}/boot-access.log combined
</VirtualHost>
EOF

sudo a2enmod ssl
sudo a2ensite beskar7
sudo systemctl reload apache2
```

### 3. Dynamic Boot Service

The dynamic boot service is the critical component that bridges your DHCP/iPXE
infrastructure to the Beskar7 controller's per-host `/boot` endpoint. It receives
each host's PXE request, looks up the current boot nonce from Kubernetes, and emits
a first-stage iPXE script that chainloads the controller-rendered per-host boot
parameters.

The Beskar7 controller does not render this first-stage script: the boot
service owns the MAC to URL step, and Beskar7 owns minting and checking the
nonce. No general-purpose boot server reads the nonce from Beskar7's Secret, so
the service is specific to Beskar7.

#### What the boot service must do for each request

1. Extract the requesting NIC's MAC address from the iPXE `${net0/mac}` variable
   (passed as a query parameter, e.g. `?mac=52:54:00:12:34:56`). The first
   request, straight from DHCP, has no `?mac=`: iPXE does not expand
   `${net0/mac}` in a DHCP filename. Answer it with a script that chains back to
   the boot service with `?mac=${net0/mac}`, and handle the second request below.
2. Look up the corresponding `PhysicalHost` (namespace and name) from your MAC →
   host mapping.
3. Read the current nonce plaintext from the Kubernetes Secret:
   ```
   kubectl -n <namespace> get secret <hostName>-bootstrap-token -o jsonpath='{.data.plaintext-boot-nonce}' | base64 -d
   ```
   The nonce changes on every provision cycle. Read it fresh for every boot
   request — never cache it.
4. Return an iPXE script that chainloads:
   ```
   https://<beskar7.api>/api/v1/boot/<namespace>/<hostName>/<nonce>?mac=${net0/mac}
   ```

#### Reference implementation

[`examples/boot-service`](../examples/boot-service/README.md) is a small, optional
Go service that does exactly the steps above. It reads a MAC-to-host file you
maintain, reads each nonce fresh with `get` on the named Secrets only, serves
HTTPS, and never logs a nonce or token. Its README covers building and running
it, the least-privilege RBAC in [`rbac.yaml`](../examples/boot-service/rbac.yaml),
iPXE certificate trust and troubleshooting. It also states what the service can
reach: Kubernetes RBAC grants a whole Secret, so a boot service can read each
listed host's bearer token as well as its nonce. You can run it as it is, adapt
it, or write your own that follows the same steps.

The controller's `/boot` handler validates the nonce, consumes it, reads the bearer
token from the Secret, and returns the complete per-host iPXE script. Your boot
service only constructs the URL — it does not know or pass any `beskar7.*` kernel
parameters.

### 4. Inspector Image

The `beskar7-inspector` is a static Rust `x86_64-unknown-linux-musl` binary used
directly as the initramfs `/init`. Each
[beskar7-inspector release](https://github.com/beskar7/beskar7-inspector/releases)
publishes `vmlinuz`, `initrd.img`, `sha256sums.txt` and a cosign bundle for the
checksums, so you do not need to build it. Pick a release that speaks the
contract version your controller serves (see
[Matching the inspector to the controller](upgrading.md#matching-the-inspector-to-the-controller)), then
download and verify the files on the boot server. Look up the current release on
the releases page; the tag below is an example:

```bash
REL=https://github.com/beskar7/beskar7-inspector/releases/download/v0.9.0
sudo mkdir -p /var/www/boot/inspector && cd /var/www/boot/inspector
sudo curl -fsSLO $REL/vmlinuz
sudo curl -fsSLO $REL/initrd.img
sudo curl -fsSLO $REL/sha256sums.txt
sha256sum -c sha256sums.txt --ignore-missing
```

Verify the cosign bundle before you serve the files. The inspector's
[install guide](https://github.com/beskar7/beskar7-inspector/blob/main/docs/install.md#verify-the-files)
shows how. The release image `ghcr.io/beskar7/beskar7-inspector` also
carries both files at `/vmlinuz` and `/initrd.img`.

To build from source instead, clone `https://github.com/beskar7/beskar7-inspector.git`
and run `make image` (requires Docker with buildx). It runs the multi-stage
`Dockerfile`: it compiles the static musl binary, assembles a minimal initramfs
(the binary as `/init` plus the kernel modules it needs), and writes
`build/vmlinuz` and `build/initrd.img`, which you copy to
`/var/www/boot/inspector/`.

Set `Beskar7Machine.Spec.InspectionImageURL` to the base URL where you serve
these files (HTTPS recommended):

```yaml
spec:
  inspectionImageURL: https://boot-server.example.com/inspector
```

The controller's `/boot` endpoint appends `/vmlinuz` and `/initrd.img` to this URL
to form the `kernel` and `initrd` lines of the rendered iPXE script.

### 5. Operating System Images

The target OS is a **Kairos whole-disk raw image**. The inspector streams it
directly to the target disk and verifies its SHA-256 before booting into it.

#### Hosting the image

Serve the raw image over HTTP or HTTPS from any file server. Set
`Beskar7Machine.Spec.TargetImageURL` to its URL and
`Beskar7Machine.Spec.TargetImageDigest` to its `sha256:` digest (see "Computing
the target image digest" below). Plain HTTP is acceptable for the image server
because the inspector verifies the image's content digest, not TLS.

```bash
# Example: serve a Kairos raw image from nginx
sudo mkdir -p /var/www/boot/images

# Place your Kairos whole-disk raw image here.
# The image must be a raw whole-disk image (not a tar.gz or ISO).
sudo cp /path/to/kairos-standard-amd64-generic-v3.x.y.raw /var/www/boot/images/kairos-v3.x.y.raw
```

Plain HTTP image server example (separate from the HTTPS boot server):

```bash
# Minimal nginx serving images over plain HTTP on a dedicated IP or port
server {
    listen 192.168.1.10:8080;

    root /var/www/boot/images;
    autoindex on;

    location / {
        client_max_body_size 50G;
        send_timeout 600s;
    }
}
```

#### Computing the target image digest

Set exactly one of `Beskar7Machine.Spec.TargetImageDigest` and
`Beskar7Machine.Spec.TargetImageDigestURL`. The URL form points at an HTTPS
checksum file (`sha256sum` format) that the controller reads and pins before it
claims a host. This section covers the first form.

`Beskar7Machine.Spec.TargetImageDigest` must be the SHA-256 of the **exact bytes**
served at `Beskar7Machine.Spec.TargetImageURL`. The inspector verifies the written
image against this digest and refuses to proceed to mount, inject user-data, or
reboot if the digest does not match. It is the sole integrity and authenticity
anchor for the OS image.

Compute it over the pinned artifact you serve:

```bash
# Compute the digest
sha256sum /var/www/boot/images/kairos-v3.x.y.raw

# Example output:
#   a3f1d2e4...abcd1234  kairos-v3.x.y.raw
#
# Format it as sha256:<hex> for the CRD field:
#   sha256:a3f1d2e4...abcd1234
```

Set the CRD fields accordingly:

```yaml
spec:
  targetImageURL: http://192.168.1.10:8080/kairos-v3.x.y.raw
  targetImageDigest: sha256:a3f1d2e4...abcd1234
```

The digest must exactly match what `sha256sum` produces for the artifact at that
URL. Pin the URL to a specific, immutable artifact — never point `targetImageURL`
at a mutable path whose bytes can change after you compute the digest. The
inspector verifies the written image byte-for-byte against this digest before
booting into it; any content change (however small) causes an abort.

The accepted format is `sha256:` followed by exactly 64 lowercase hex characters,
matching the CRD pattern `^sha256:[a-f0-9]{64}$`. The controller validates this
format at `/boot` render time and returns an opaque failure if it is malformed.

---

## Network Architecture

### Simple Single-Network Setup

```
  Network: 192.168.1.0/24

  Boot server       Beskar7 controller
  192.168.1.10      management cluster

  Provisioning hosts
  BMC/NIC: 192.168.1.100–.200
```

### Production Multi-Network Setup

```
Management Network (BMC): 10.0.1.0/24

  Beskar7 controller          BMCs
  management cluster          10.0.1.100–.200

Provisioning Network (PXE): 10.0.2.0/24

  Boot server                 Server NICs
  10.0.2.10                   10.0.2.100–.200

Production Network: 10.0.3.0/24

  Server NICs (post-provision)
  10.0.3.100–.200
```

In the multi-network setup, `--bootstrap-url-base` must be set to an address
reachable from the provisioning network — typically a LoadBalancer IP or NodePort
on that network. Both the `/boot` chainload URL (in the first-stage iPXE script)
and `beskar7.api` (rendered into the kernel cmdline) must be the same externally-
routable address.

---

## Firewall Configuration

### Boot Server

```bash
# DHCP
sudo ufw allow 67/udp
sudo ufw allow 68/udp

# TFTP (serves ipxe.efi to firmware PXE clients)
sudo ufw allow 69/udp

# HTTPS for boot artifacts and dynamic chainload service
sudo ufw allow 443/tcp

# Plain HTTP for OS image serving (optional, on a separate port if preferred)
sudo ufw allow 8080/tcp
```

### Beskar7 Controller

The manager listens on:

- `:8443` — Prometheus metrics (HTTPS, authenticated; see [Security](security/README.md)).
- `:8082` — host callback endpoint (HTTPS, set by `--inspection-port`); eight
  routes plus an open `/healthz`:
  - `GET /api/v1/boot/{ns}/{host}/{nonce}` — nonce-gated, not bearer-gated
  - `POST /api/v1/inspection/{ns}/{host}` — bearer-gated
  - `GET /api/v1/bootstrap/{ns}/{host}` — bearer-gated
  - `GET /api/v1/network-data/{ns}/{host}` — bearer-gated
  - `POST /api/v1/provisioned/{ns}/{host}` — bearer-gated
  - `POST /api/v1/provision-failed/{ns}/{host}` — bearer-gated
  - `POST /api/v1/cleaned/{ns}/{host}` — bearer-gated (cleaning run's token)
  - `POST /api/v1/clean-failed/{ns}/{host}` — bearer-gated (cleaning run's token)
- `:9443` — Beskar7Cluster webhook (when `--enable-webhook=true`).

If the boot network is segregated from the cluster network, ensure the provisioning
subnet can reach the manager on `:8082`. The chart's NetworkPolicy is off by
default (`networkPolicy.enabled: false`); when you enable it, it allows ingress
on `:8082` from any source, because bare-metal IPs cannot be listed and the
per-host token/nonce is the access control.

```bash
# On any iptables-based firewall between the provisioning subnet and the cluster:
sudo ufw allow 8082/tcp     # Beskar7 callback endpoint
sudo ufw allow 6443/tcp     # Kubernetes API (if the boot service reads Secrets directly)
```

---

## DNS Configuration

Optional but useful for the boot server hostname. Not required for `beskar7.api`
when using an IP-literal (recommended). A hostname works only if your DHCP server
offers DNS servers that resolve it.

```bash
# Add to /etc/hosts or your DNS server
192.168.1.10    boot-server boot-server.example.com
192.0.2.10      beskar7-api
```

---

## Validation

### Test DHCP

```bash
# On boot server
sudo tcpdump -i eth0 port 67 or port 68

# On test client
sudo dhclient -v eth0
```

### Test HTTPS Boot Server

```bash
# Verify kernel and initrd are reachable over HTTPS
curl -fI https://boot-server.example.com/inspector/vmlinuz
curl -fI https://boot-server.example.com/inspector/initrd.img
```

### Test the Dynamic Boot Service

```bash
# Replace MAC and address with real values
curl -sf "https://boot-server.example.com:8443/ipxe/chain?mac=52:54:00:aa:bb:cc"
# Expected: a valid #!ipxe script containing a chain https://... line

# The first request from DHCP carries no MAC and must chain back with one
curl -sf "https://boot-server.example.com:8443/ipxe/chain"
# Expected: a #!ipxe script whose chain line ends in ?mac=${net0/mac}
```

### Test the Controller /boot Endpoint

```bash
# Read the current nonce for a host (requires kubectl access)
NONCE=$(kubectl -n default get secret worker-01-bootstrap-token \
  -o jsonpath='{.data.plaintext-boot-nonce}' | base64 -d)

# Fetch the rendered script
curl -fk "https://192.0.2.10:8082/api/v1/boot/default/worker-01/${NONCE}"
# Expected: a valid #!ipxe script with beskar7.* params on the kernel line
# Note: after this fetch the nonce is consumed; the host needs a fresh provision
# cycle to get a new one.
```

### Test iPXE Boot

```bash
# Boot a test server and watch the serial console.
# Expected sequence:
# - DHCP request and response
# - iPXE downloads the first-stage chainload script
# - First-stage chainloads https://<api>/api/v1/boot/.../
# - Controller renders and returns the full per-host iPXE script
# - Kernel and initrd download over HTTPS from your boot server
# - Inspector boots as PID 1, probes hardware, POSTs report to /inspection (202)
```

---

## Troubleshooting

### DHCP Not Working

```bash
# Check dnsmasq is running
sudo systemctl status dnsmasq

# Check logs
sudo journalctl -u dnsmasq -f

# Test DHCP manually
sudo dhcping -s 192.168.1.10
```

### HTTPS Boot Server Not Accessible

```bash
# Check nginx
sudo systemctl status nginx
sudo nginx -t

# Check logs
sudo tail -f /var/log/nginx/boot-error.log

# Test locally
curl -v https://localhost/inspector/vmlinuz
```

### Nonce Expired or Already Consumed

If a host fails to chainload within the ~10-minute nonce TTL, or if the nonce was
already consumed by a previous boot attempt, the `/boot` endpoint returns an opaque
`404`. A consumed nonce is served again only to the address that consumed it and
only for 2 minutes, so a retry that comes later, or through a different address
(another proxy hop, a changed DHCP lease, a `curl` from your workstation), gets the
`404` too. The host needs a fresh provision cycle:

```bash
# Delete and recreate the Beskar7Machine to trigger re-provision
kubectl delete beskar7machine <name> -n <namespace>
# Recreate or let CAPI recreate it; the controller mints a fresh nonce at triggerInspection.
```

### `/boot` Returns 404

Every `/boot` failure returns the same `404` with the body `not found`, so the
response does not say why; the manager's logs do (most at `V(1)`). Check, in order:

1. The nonce is current: read it fresh from the Secret, and see "Nonce Expired
   or Already Consumed" above.
2. The `PhysicalHost` is claimed, and its `ConsumerRef` names the
   `Beskar7Machine` the Secret was minted for.
3. `Beskar7Machine.Spec.InspectionImageURL` and `TargetImageURL` are `http://` or
   `https://` URLs with a host and no whitespace.
4. The digest is set and well formed. With `targetImageDigestURL` the controller
   must have resolved it, so wait for the machine to report the digest.
5. `spec.staticIP`, `spec.targetDisk`,
   `spec.hardwareRequirements.targetDisk` and `PhysicalHost.Spec.Inspector.Console`
   hold valid values; an invalid one fails the render instead of being dropped.
6. The inspector's kernel command line fits in 2047 bytes. The log says `kernel
   command line too long` with its size, at the default verbosity. See
   [Keep the callback CA small](#keep-the-callback-ca-small).
7. The callback CA is readable from `--inspection-cert-dir` (`ca.crt`).

A `429` is the per-address rate limit (1 request per second, burst of 5), not a
nonce problem; see the section on preserving the client address.

### Server Won't PXE Boot

1. Is PXE boot enabled in BIOS/UEFI firmware settings?
2. Is network boot first in the boot order?
3. Is the server on the same network segment as the DHCP server?
4. Check the server's serial console or BMC console for errors.

### Inspector Image Won't Boot

1. Can you download `vmlinuz` and `initrd.img` manually over HTTPS?
   ```bash
   curl -fI https://boot-server.example.com/inspector/vmlinuz
   ```
2. Is `Beskar7Machine.Spec.InspectionImageURL` set to the correct HTTPS base URL?
3. Is the `/boot` endpoint reachable from the provisioning network?
4. Review the serial console for kernel panics or inspector error messages.
   After a failure the inspector prints the error and stops; it has no shell
   and no debug mode.

### Digest Verification Failures

If the inspector aborts after writing the OS image (before mount/inject/reboot),
the digest did not match:

1. Recompute the digest: `sha256sum /path/to/image.raw`
2. Confirm `Beskar7Machine.Spec.TargetImageDigest` is `sha256:<hex>` with exactly
   64 lowercase hex characters after the colon.
3. Confirm the artifact at `TargetImageURL` has not changed since you computed the
   digest. The URL must point to a pinned, immutable artifact.
4. After the fix, delete and recreate the `Beskar7Machine` to trigger a fresh
   provision cycle.

---

## Advanced Configuration

### HTTPS/TLS for Boot Server

Use a certificate that covers the boot server hostname (the one in your DHCP boot
URL) and the `beskar7.api` external address. Let's Encrypt works if both names are
DNS-accessible:

```bash
sudo apt install certbot python3-certbot-nginx
sudo certbot --nginx -d boot-server.example.com
```

For a self-signed CA (common in closed provisioning networks), distribute the CA to
the controller's cert-manager issuer so the `/boot` endpoint's `beskar7.ca` inline
bundle is correct. The boot server's cert is separate from the callback server's
cert: the inspector verifies the callback CA from the cmdline, not from the OS
trust store. iPXE fetches both the boot service and the controller's `/boot`
over HTTPS, and trusts only public CAs unless it is built with `TRUST=`
([ipxe.org/crypto](https://ipxe.org/crypto)). With a private CA, build iPXE with
the CAs of both certificates. With the Helm chart's default self-signed issuer,
the controller's certificate is its own CA and changes when cert-manager renews
it, so rebuild iPXE after each renewal, or use an issuer with a long-lived CA.

### Keep the callback CA small

`/boot` passes the callback CA to the inspector on the kernel command line, and the kernel keeps only 2047 bytes
of it. When the line is longer, `/boot` makes it shorter in two steps:

1. It leaves out the consoles of `spec.inspector.console`.
2. *From v0.18.0*, it sends the CA in a shorter form, as `beskar7.ca-der`, and keeps the consoles if they fit then. The
   manager logs `sending the callback CA as beskar7.ca-der`. **This needs an inspector at contract `v5.5` or later**
   (inspector `v0.10.0`). An older one stops with `missing or empty required kernel cmdline parameter(s): beskar7.ca` on the
   console, and the machine fails with `InspectionTimedOut`.

If the line still doesn't fit, `/boot` answers `404`, the host never starts the inspector, and the machine fails with
`InspectionTimedOut`.

The other parameters take about 400 to 600 bytes, depending on your URLs, names and disk pin. A
[target disk requirement](beskar7machine.md#target-disk-requirement) (*from v0.18.0*) takes up to 297 more. Check what
the CA takes in its normal form; the shorter one takes about 70% of that:

```bash
kubectl get secret <callback-cert-secret> -n capb7-system -o jsonpath='{.data.ca\.crt}' | wc -c
```

| Callback CA (one certificate, short name) | Bytes | Bytes in the shorter form | Fits |
|---|---|---|---|
| ECDSA P-256 | about 800 | about 550 | yes |
| RSA 2048 | about 1500 | about 1100 | yes, unless your URLs and names are very long |
| RSA 4096 | about 2450 | about 1800 | no |
| Default certificate: release manifests (clusterctl, kustomize), or Helm with `certManager.enabled: false` | about 1560 | about 1100 | as RSA 2048 |
| Default certificate: Helm chart with cert-manager | about 1490 | about 1050 | as RSA 2048 |

Up to `v0.17.0` there is no shorter form, so the larger number counts: an RSA 2048 CA, the default certificate included,
then only fits with short names and URLs.

An install that was first made with `v0.16.1` or older may still have the old, larger default certificate, see
[Upgrading](upgrading.md#v0161-to-v0170-contract-v52-first-boot-started-by-beskar7).

If your CA doesn't fit, or you can't upgrade the inspector yet, issue the callback certificate from another CA with a
short name and an ECDSA P-256 key. If iPXE fetches `/boot` itself over HTTPS, an ECDSA certificate needs iPXE 2.0 or
later; with an older iPXE use an RSA 2048 CA.

### Multi-NIC Hosts (BOOTIF)

When a host has multiple NICs, the inspector needs to know which one to configure
for DHCP. The `/boot` endpoint renders a `BOOTIF=01-<mac-with-dashes>` parameter
if the first-stage iPXE appends `?mac=${net0/mac}` to the chainload URL. Your
dynamic boot service must pass this through:

```
https://<api>/api/v1/boot/<ns>/<host>/<nonce>?mac=${net0/mac}
```

The controller validates the MAC (must be a colon-separated 6-octet hex string);
a malformed value is silently omitted rather than rendered onto the cmdline. When
`BOOTIF` is absent, a single-NIC host uses its one NIC; on a multi-NIC host the
inspector runs DHCP on every link and uses the one that wins, preferring a lease
with a default gateway (§8.2 of `docs/inspector-contract.md`).

---

## Production Checklist

- [ ] DHCP server configured and tested: firmware PXE gets `ipxe.efi` over TFTP, iPXE gets the HTTPS boot-service URL
- [ ] Boot server running HTTPS with a valid certificate
- [ ] `vmlinuz` and `initrd.img` deployed and reachable over HTTPS
- [ ] Dynamic boot service implemented and tested (MAC → nonce URL resolution)
- [ ] MAC-to-PhysicalHost mapping populated for all enrolled hosts
- [ ] `Beskar7Machine.Spec.InspectionImageURL` set to HTTPS base URL of boot server
- [ ] OS image hosted (HTTP or HTTPS)
- [ ] `Beskar7Machine.Spec.TargetImageURL` set to pinned, immutable artifact URL
- [ ] `Beskar7Machine.Spec.TargetImageDigest` computed and set (`sha256:<64-hex>`)
- [ ] `--bootstrap-url-base` set to an externally-reachable IP-literal or hostname
- [ ] Callback server TLS cert SAN covers the `--bootstrap-url-base` address
- [ ] Firewall rules allow provisioning subnet → controller `:8082`
- [ ] DNS entries created (optional; IP-literal recommended for `beskar7.api`)
- [ ] Network segregation implemented (optional)
- [ ] Monitoring configured

---

## Next Steps

After setting up iPXE infrastructure:

1. Create `PhysicalHost` resources for your bare-metal inventory.
2. Test the inspection workflow end-to-end with a single host.
3. Deploy your first `Beskar7Machine`.
4. Monitor provisioning with `kubectl get physicalhost,beskar7machine -A`.

See [README](../README.md) for usage examples and
[inspector-contract.md](inspector-contract.md) for the authoritative wire-protocol
specification.
