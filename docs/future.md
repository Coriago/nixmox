# Nixmox Future Requirements

These requirements were removed from [requirements.md](requirements.md) to make v1 easier to build.
They cover TLS, enrollment trust, and secrets management. They use the simplified membership
statuses (unjoined, member, member-stable). When one of them is adopted, move it back into
requirements.md and update the records it affects.

## node identity and TLS
- when nixmox starts for the first time, a TLS private key is also created and persisted next to the node id
- clusters are assigned a CA when they are created
- backend systems use encrypted traffic when talking with NATS; NATS endpoints use `tls://`
- each member's NATS client uses its private key, a certificate issued by the cluster CA, and the public CA
- TLS certificates must cover the connection names/IPs used, including LAN and overlay endpoints
- NATS TLS and secrets are generated and managed internally, with no user setup

**Node persistent state record additions**<br>
Location: Local host (persistent)
```yaml
identity:
  privateKeyFile: /var/lib/nixmox/node.key
```

**Cluster identity record additions**<br>
Location: NATS
```yaml
ca:
  certificate: "<public CA certificate PEM>"
  credentialId: cluster-ca
```

**Install-prepare / install-finalize preservation record additions**<br>
Private files carried into the installer and then into the installed system.
```yaml
identity:
  privateKeyFile: node.key
cluster:
  certificateFile: node.crt
  caFile: cluster-ca.crt
  natsEndpoints:
    - tls://192.168.1.20:4222
```

## enrollment security
- enrollment establishes trust; it does not require a previously known cluster or node identity
- removed nodes cannot join the cluster
- the contact host is the certificate issuer throughout enrollment
- discovery-based requests keep the selected public-key thumbprint: the cluster CA key for a discovered cluster, or the node key for a discovered unjoined node
- rejections are saved so that later requests matching the endpoint, public key, or node id are blocked; matching any one is enough. A rejection can still be removed if it was a mistake.
- a cluster seed embeds a token that lets the node complete enrollment without approval

### key exchange
This is a variant of a typical CSR flow.
Validation happens at every step to make sure the original request is still talking to the same cluster or node.

unjoined node flow
1. the unjoined node sends its CSR along with its node id, name, and public key
- unjoined -(name,id,public-key,csr)-> cluster POST `<cluster>/internal/enrollment/request` returns the request id and the public CA
- if discovery was used, check that the cluster CA public-key thumbprint matches the returned public CA
- the unjoined node saves and persists the public CA along with the request id and contact endpoint
2. the contact host validates the CSR before saving the enrollment record
- on approval, the contact host issues the certificate and saves it on the request
3. after approval
- the contact host sends the signed certificate along with the request id to POST `<unjoined>/internal/enrollment/confirm`
- the unjoined node checks the request id, CA signature, node identity, and certificate public key against its saved request and local key
4. the unjoined node configures its NATS client with its private key, the newly issued certificate, and the public CA

cluster flow
- the contact host copies the expected node-key thumbprint from the discovery into the enrollment record
- POST `<nodeX>/internal/enrollment/add` also carries the public CA
- nodeX responds with its CSR as well as its node id and name
- node1 validates the CSR and checks its node identity and public-key thumbprint against the selected discovery before issuing
- node1 saves the CSR and issued certificate on the enrollment record and sends the signed certificate with the confirmation
- nodeX checks the request id, CA signature, node identity, and certificate public key against the details saved during /add and its local key

**Enrollment request record additions**<br>
Location: NATS
```yaml
joiningNode:
  publicKeyThumbprint: "sha256:<birch public key digest>"
  csr: "<birch CSR PEM>"
  issuedCertificate: "<birch certificate PEM signed by the cluster CA>"
cluster:
  caPublicKeyThumbprint: "sha256:<cluster CA public key digest>"
  caCertificate: "<public cluster CA certificate PEM>"
  natsEndpoints:
    - tls://cedar.local:4222
```

**Discovery broadcast additions**<br>
Location: Network discovery broadcast (and the discovery listener record's advertisement)
```yaml
identity:
  kind: cluster-ca # or node for an unjoined node
  publicKeyThumbprint: "sha256:<cluster CA or node public key digest>"
```

## signed force removal
- the removal payload from the cluster is signed by the cluster so the node can confirm it is valid

**Signed force-removal response**<br>
Location: Daemon HTTP response
```yaml
payload:
  clusterId: cluster1
  nodeId: node2
  removedAt: "2026-10-29T18:10:00Z"
signature: "<cluster signature>"
```

## credentials
- credentials are secret values stored in the cluster and used for the cluster CA, git, sops, or nix signing
- all members get access to cluster credentials
- secrets in credentials are encrypted using sops and age keys generated from the ssh host keys
- each member publishes its SSH-derived age public key on its membership record
- one global credential-store record contains the member ids and their current public age keys, maintained from membership records
- each credential record in NATS stores the complete SOPS-encrypted file, including embedded decryption metadata, in its content field; no .sops.yaml is stored for the credential store
- membership or public-key changes update the global recipient record and all existing credential documents; changing the global record alone does not change decryption access
- every time a member is added, its public key is added to sops and keys are updated
- members removed from the cluster are removed from the recipient list; member-stable to member does not revoke access
- credential sops is set up when the cluster is created and stores the cluster CA and default nix signing key
- actions that require credentials are performed on hosts that have access to the credentials
- EX: publishing a configuration, updating its SOPS rules, or enrolling another host
- daemons handle new credentials through NATS subscriptions

**Membership record additions**<br>
Location: NATS
```yaml
agePublicKey: "<SSH-derived host age public key>"
```

**Credential store record**<br>
Location: NATS
```yaml
clusterId: cluster1
recipients: # Current members and public keys from membership records.
  - nodeId: node1
    agePublicKey: "<node1 age public key>"
  - nodeId: node2
    agePublicKey: "<node2 age public key>"
```

**Encrypted credential record**<br>
Location: NATS
```yaml
id: githubCredentialId
name: private-repository-access
type: git
content: |
  <complete SOPS-encrypted file, including its embedded metadata>
```

### git credentials
- credentials can be associated with a tracked repo, for publishing to the repo or authenticating to a private repo
- credentials for the remote repo must be set before a configuration can be published

**Tracked repository with credentials**<br>
Location: NATS
```yaml
id: repo2
name: private-configs
rootDir: .
url: git@github.com:example/private-configs.git
credentialId: githubCredentialId
ref: main
sha: "567856785678"
```

### recipe observation
- clusterCreds: the credentials attached to the cluster (ids only, never the secret values)

### cache signing key
- the private cache signing key is added as a cluster credential and distributed to all members
- cluster cache information references it as `signingCredentialId: nix-signing-key`

## security posture
- there is a basic authorization policy for NATS
  - actions for a specific host can only be performed by that host's local daemon, not by remote daemons

```
(cli, tui, gui) <-(http/sse)-> daemon <-tls-> nats jetstream server
                                  |                 |
                                 http              tls
                                  |                 |
                               daemon <-tls-> nats jetstream server
```
