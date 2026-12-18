# Reference dynamic boot service

An optional, minimal implementation of the dynamic boot service that
[docs/ipxe-setup.md](../../docs/ipxe-setup.md#3-dynamic-boot-service) describes. It is an example to run as it is or
adapt, not part of the controller: the controller does not need it, and you can use any service that does the same
job. It uses the same Go module as the controller and no other dependencies.

## What it does

iPXE calls it twice for every boot:

1. The first request comes straight from DHCP and carries no MAC, because iPXE does not expand `${net0/mac}` in a
   DHCP filename. The service answers with a script that calls it again with `?mac=${net0/mac}`.
2. For the second request, it looks the MAC up in a file you maintain, reads the host's current boot nonce from the
   Secret `<host>-bootstrap-token` (key `plaintext-boot-nonce`), and answers with a script that chains to the
   controller:

   ```
   https://<controller-url>/api/v1/boot/<namespace>/<host>/<nonce>?mac=${net0/mac}
   ```

The controller then checks the nonce and renders the host's full boot script. The service reads the Secret on every
request and caches nothing, because each nonce is valid once and for about 10 minutes. It answers `404` for an
unknown MAC and for a host with no Secret or no nonce, which is any host the controller is not booting.

## Trust and permissions

- **The MAC authenticates nothing.** Anything on the provisioning network can send another host's MAC, get its
  nonce URL and fetch `/boot` before that host does, which hands out the host's bearer token. Run the service only on
  a provisioning network you trust, as [docs/ipxe-setup.md](../../docs/ipxe-setup.md#step-2-operator-boot-service-resolves-mac--nonce-url)
  explains.
- **The service can read each listed host's bearer token.** Kubernetes RBAC grants access to a whole Secret, not to
  one key, and the controller keeps the nonce and the bearer token in the same Secret. Treat the service, and the
  Kubernetes credentials it runs with, as holders of every listed host's provisioning credentials. Narrowing this
  would need the controller to store the nonce separately.
- **It needs only `get` on named Secrets.** [rbac.yaml](rbac.yaml) grants `get` on each `<host>-bootstrap-token`
  by name, because RBAC cannot match a name pattern. Do not grant `get` on all Secrets in the namespace: that also
  covers the BMC credentials. The service needs no other access and no cluster-wide permission.
- **Everything is HTTPS.** The script it returns carries the nonce, so the service serves only HTTPS and refuses to
  start with an `http://` URL. It never logs a nonce or a token.

## Prerequisites

- DHCP and TFTP that hand out iPXE, set up as in [docs/ipxe-setup.md](../../docs/ipxe-setup.md#quick-setup-dnsmasq--nginx).
- An iPXE build that trusts the CA of this service's certificate and the CA of the controller's callback
  certificate. iPXE fetches both over HTTPS. A stock iPXE build trusts only publicly trusted CAs
  ([ipxe.org/crypto](https://ipxe.org/crypto)), so with a private CA build iPXE with both CAs embedded, for example
  `make bin-x86_64-efi/ipxe.efi TRUST=boot-ca.crt,controller-ca.crt`. With the Helm chart's default self-signed
  issuer, the controller's `ca.crt` (in the Secret `capb7-webhook-server-cert`) is the serving certificate itself and
  changes when cert-manager renews it, so an iPXE build that embeds it must be rebuilt after each renewal. An issuer
  with a long-lived CA avoids that.
- The controller's callback endpoint reachable from the hosts, as
  [docs/ipxe-setup.md](../../docs/ipxe-setup.md#beskar7api-must-be-externally-reachable) describes.
- Kubernetes credentials for the service account in [rbac.yaml](rbac.yaml): a kubeconfig when the service runs on a
  boot server, or the pod's service account when it runs in the cluster.

## Build and run

From the repository root:

```bash
go build -o bin/boot-service ./examples/boot-service

# Edit the copies: one hosts entry and one Role resourceName per host.
cp examples/boot-service/hosts.example.yaml hosts.yaml
kubectl apply -f examples/boot-service/rbac.yaml

# A kubeconfig for the service account, here with a token that expires after a day.
TOKEN=$(kubectl -n default create token beskar7-boot-service --duration=24h)
kubectl config set-credentials beskar7-boot-service --token="$TOKEN" --kubeconfig=boot-service.kubeconfig
# Add the cluster and a context to boot-service.kubeconfig as for any other user.

bin/boot-service \
  --kubeconfig=boot-service.kubeconfig \
  --hosts=hosts.yaml \
  --tls-cert=/etc/ssl/boot-service/tls.crt \
  --tls-key=/etc/ssl/boot-service/tls.key \
  --listen=:8443 \
  --self-url=https://boot-server.example.com:8443/ipxe/chain \
  --controller-url=https://192.0.2.10:8082
```

Point iPXE at it, for example in dnsmasq:

```
dhcp-boot=tag:ipxe,https://boot-server.example.com:8443/ipxe/chain
```

The service reads the hosts file once at start. Restart it after you change the file, and add the matching
`resourceNames` entry to the Role.

## Expected sequence

1. The controller claims the host, writes a new nonce to `<host>-bootstrap-token` and PXE-boots it.
2. Firmware loads iPXE over TFTP; iPXE requests `https://boot-server.example.com:8443/ipxe/chain`.
3. The service answers with a script that calls it again with the MAC.
4. The service logs `chaining host to its boot script` with the MAC and host, and returns the chain to `/boot`.
5. The controller's `/boot` renders the inspector's kernel line; iPXE fetches the kernel and initrd and boots.

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| `404 unknown mac`, log `unknown MAC` | The MAC is not in the hosts file, or iPXE booted from another NIC than the one listed. |
| `404 host is not being booted` | No `<host>-bootstrap-token` Secret or no nonce in it: the host is not claimed, onboarded or cleaning right now. |
| `500`, log `reading the boot nonce failed` with `forbidden` | The Role does not list that host's Secret, or the kubeconfig belongs to another identity. |
| iPXE reports a certificate or permission error | The iPXE build does not trust the CA of this service or of the controller (see Prerequisites). |
| `/boot` answers `404` | The nonce expired or was already used. The controller mints a new one on the next boot attempt. |

## Tests and limits

`go test ./examples/boot-service/` runs the request handling and the hosts file parsing against synthetic data
and a fake Kubernetes client. The service has not been run against real hardware or a live network boot. It is a
single process with no high availability, and it serves only the MAC table you give it.
