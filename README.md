# Karnadhar

> **Declarative YAML orchestration for cloud infrastructure.**

[![GitHub Release](https://img.shields.io/github/v/release/adu013/karnadhar)](https://github.com/adu013/karnadhar/releases)
[![Status](https://img.shields.io/badge/Status-Active%20Development-orange)](#roadmap)
[![Go Version](https://img.shields.io/badge/Go-1.25-%2300ADD8?logo=go)](https://go.dev/dl/)
[![Go Reference](https://img.shields.io/badge/go.dev-reference-007d9c?style=flat-square&logo=go&logoColor=white%22)](https://go.dev/doc/#references)
[![License](https://shields.io/badge/license-Apache%202-blue)](LICENSE)

**Website:** [karnadhar.dev](https://karnadhar.dev) · **Documentation:** [docs.karnadhar.dev](https://docs.karnadhar.dev) · **Provider Plugins:** [adu013/karnadhar-providers](https://github.com/adu013/karnadhar-providers)


**Karnadhar** (Sanskrit for *"helmsman"*) is a lightweight, open-source Infrastructure-as-Code CLI written in Go. Declare your cloud architecture in clean YAML manifests, preview live diffs directly against your cloud provider, and keep an immutable, human-readable audit trail of every change.

## Why Karnadhar?

* **Clean, Familiar YAML:** Describe your infrastructure in concise `.kd.yaml` files that read like clear documentation.
* **Live Cloud Truth:** Every `plan` and `migrate` queries live cloud APIs directly, reconciling reality with your desired specification.
* **Automatic Dependency Graph:** Reference outputs across resources (`${VPC.main.id}`, `${Subnet.public-1.id}`) and Karnadhar orders creation and reverse teardown automatically.
* **SQL-Migration-Style CSV Audit Ledger:** Every `migrate`, `adopt`, or `destroy` writes plain, timestamped CSV files (`<UTC>-update.csv`, `<UTC>-state.csv`, and an append-only `applied.csv` with SHA-256 checksums)—easy to inspect in Git, terminal tools, spreadsheets, or compliance audits.
* **Zero-Config S3 State & Distributed Locking:** Automatically bootstraps and hardens `karnadhar-state-<account>-<region>` (AES256 encryption, versioning, public access blocked) and prevents concurrent runs via atomic S3 conditional writes (`If-None-Match: *`).
* **Brownfield Cloud Adoption (`kd adopt`):** Import existing console-created AWS resources into declarative `*.kd.yaml` files and your state ledger in one command.
* **Live Drift Detection (`kd drift`):** Detect out-of-band console edits (`IN_SYNC`, `DRIFTED`, `MISSING`, `ORPHANED`) with CI-friendly exit codes (`0` clean, `2` drift detected).

## Quickstart

### Prerequisites

* **Go 1.25+** installed, with `$(go env GOPATH)/bin` added to your `PATH` (so `karnadhar` and installed provider plugins can be discovered).
* **AWS Credentials** configured locally via `aws configure`, `AWS_PROFILE`, or `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` (when using the AWS provider).


### Install Karnadhar
```bash
go install github.com/adu013/karnadhar@latest
```
*(Or build from source: `git clone https://github.com/adu013/karnadhar.git && cd karnadhar && go install .`)*

Ensure your AWS credentials are configured in your environment (`aws configure` or `AWS_PROFILE`).

### Install a Provider
> Visit https://github.com/adu013/karnadhar-providers for more info.

```bash
karnadhar plugin install aws
```

### Initialize a Project

#### OPTION A: Use prebuilt init command

```bash
mkdir my-infra && cd my-infra
karnadhar init
```

#### OPTION B: Manually add files

```bash
mkdir my-infra && cd my-infra
```

[Mandatory] Configure your target environment in `config.yaml`:
```yaml
project: my-app
environment: prod
provider: aws
region: ap-southeast-2
backend: s3
```

### Declare Your Infrastructure (`stack.kd.yaml`)
```yaml
kind: VPC
name: demo-app-dev-vpc
spec:
  cidrBlock: 10.0.0.0/16
  enableDnsHostnames: true
  enableDnsSupport: true
---
kind: Subnet
name: demo-app-dev-public-subnet-1
spec:
  vpcId: "${VPC.demo-app-dev-vpc.id}"
  cidrBlock: 10.0.1.0/24
  availabilityZone: ap-southeast-2a
  mapPublicIpOnLaunch: true
---
kind: EC2Instance
name: demo-app-dev-web-1
spec:
  imageId: ami-0b987af074c2b722b
  instanceType: t3.micro
  subnetId: "${Subnet.demo-app-dev-public-subnet-1.id}"
  userData: |
    #!/bin/bash
    echo "Hello from Karnadhar!" > /var/tmp/karnadhar.txt
```

### Plan, Migrate, Check Drift & Destroy
```bash
karnadhar plan             # Preview infrastructure diff against live AWS
karnadhar makemigrations   # Generate a reviewed <UTC-plan.csv> migration file without mutating state
karnadhar migrate          # Apply changes in dependency order & write CSV audit logs
karnadhar status           # View applied migration history from applied.csv
karnadhar status --live    # Compare manifests & state ledger against live AWS
karnadhar drift            # Alias for live drift check (exits with code 2 on drift)
karnadhar destroy          # Tear down resources in reverse dependency order
```

### Lifecycle & Destroy Protection
Protect stateful databases and critical infrastructure from accidental `karnadhar destroy` runs by adding `lifecycle.preventDestroy: true`. Karnadhar automatically shields both the protected resource and all of its upstream DAG dependencies (such as its `VPC` and `Subnet`), and enables AWS-level `DeletionProtection` on `RDSInstance`:

```yaml
kind: RDSInstance
name: prod-postgres
lifecycle:
  preventDestroy: true
spec:
  engine: postgres
  instanceClass: db.t4g.micro
```

### Extra
```bash
# Import live cloud resources into YAML and the state ledger
karnadhar adopt VPC <VPC Name> <VPC ID> --out network.kd.yaml

# Force-release a stale state lock
karnadhar unlock

# Run any command against local disk instead of S3
karnadhar status --local
```

## CLI Reference

| Command | Description |
| :--- | :--- |
| `adopt <Kind> <name> <cloud-id>` | Import an existing AWS resource into `*.kd.yaml` (`--out adopted.kd.yaml`) and record an `ADOPT` migration |
| `init` | Scaffold a new Karnadhar project (`config.yaml`, starter `stack.kd.yaml`, `.gitignore`, and `AGENTS.md` / `--cursor`) |
| `plan` | Preview infrastructure changes against live AWS without mutating state |
| `migrate` | Apply changes in topological DAG order and write timestamped CSV audit logs |
| `status` | Show applied migration history from `applied.csv` (pass `--live` for real-time drift status) |
| `drift` | Compare declared `*.kd.yaml` manifests and state ledger against live cloud infrastructure |
| `destroy` | Tear down managed resources in reverse topological order |
| `unlock` | Force-release a stale `.lock` object from S3 or local state |
| `version` | Print the installed `karnadhar` version |

**Global Flags:**
* `--local`: Store CSV audit logs and `.lock` in `./migrations/` instead of S3.
* `--live`: Query live cloud state during `status` checks.

## Supported AWS Resources

* **Networking & DNS:** `VPC`, `Subnet`, `InternetGateway`, `RouteTable`, `SecurityGroup`, `LoadBalancer` (ALB), `Listener`, `TargetGroup`, `Route53HostedZone`, `Route53Record`
* **Compute, Containers & Serverless:** `EC2Instance`, `ECSCluster`, `ECSService`, `LambdaFunction`
* **Security & Identity:** `IAMRole`, `IAMPolicy`
* **Database:** `RDSInstance`
* **Storage:** `S3Bucket`
* **Frontend & Hosting:** `AmplifyApp`

## Audit & State Ledger

Every `migrate`, `adopt`, or `destroy` writes plain-text CSV audit records to your configured state backend (`s3://karnadhar-state-<account>-<region>/<project>/<env>/migrations/` by default, or `./migrations/` when using `--local`):

* `<UTC>-plan.csv` - Pending migration plan created by makemigrations and verified before apply.
* `<UTC>-update.csv` — Exact `CREATE`, `UPDATE`, or `DELETE` actions executed, actor, and timestamp.
* `<UTC>-state.csv` — Point-in-time snapshot of live cloud resource IDs (`vpc-...`, `subnet-...`, `i-...`).
* `applied.csv` — Append-only history of applied migration batches.

## Roadmap

* [x] **v0.1 – v0.6:** Core YAML parser, `${Kind.name.field}` dependency resolver, topological DAG engine, CSV audit migrations, and foundational AWS providers (`VPC`, `Subnet`, `IGW`, `RouteTable`, `SecurityGroup`, `EC2`, `RDS`, `S3`).
* [x] **v0.7:** Zero-config S3 state backend with auto-hardening and atomic `If-None-Match` distributed locking (`kd unlock`).
* [x] **v0.8:** Live cloud resource adoption (`kd adopt`) to import existing AWS resources into `*.kd.yaml`.
* [x] **v0.9:** Live drift detection (`kd drift` / `kd status --live`) and state-aware dependency resolution during `plan`.
* [x] **v0.10:** `IAMRole` & `IAMPolicy` (assume-role trust policies, managed/inline attachments, instance profiles).
* [x] **v0.11:** `LoadBalancer` (ALB) & `Listener` (HTTP/HTTPS routing across subnets).
* [x] **v0.12:** `TargetGroup` (instance & IP target modes with health checks).
* [x] **v0.13:** `Route53Record` (Alias, A, and CNAME DNS records).
* [x] **v0.14:** `ECSCluster` & `ECSService` (Fargate task definitions and ALB-backed services).
* [x] **v0.15:** `LambdaFunction` (serverless functions, runtimes, environment config, IAM execution roles).
* [x] **v0.16:** `Route53HostedZone` (public and private VPC-associated DNS hosted zones).
* [x] **v0.17:** `lifecycle.preventDestroy` (engine-level destroy protection).
* [x] **v0.18:** `AmplifyApp`
* [x] **v0.19:** Cloud-agnostic core & standalone AWS provider isolation
* [x] **v0.20:** AWS-level `RDSInstance` `DeletionProtection` synced with `lifecycle.preventDestroy`.
* [x] **v0.21:** Zero-friction project scaffolding (`karnadhar init` with `--template`, `--region`, `--env`, and `--local` flags).
* [x] **v0.22:** PR-reviewable migration plans (karnadhar makemigrations+ stale-plan verification onmigrate).
* [x] **v0.23:** AI-native editor scaffolding (`karnadhar init` creates `AGENTS.md` and optional `--cursor` `.cursorrules`).
* [x] **v0.24:** Runtime `net/rpc` plugin split, public `pkg/sdk` interfaces, and external provider installation (`karnadhar plugin install`).
* [ ] **v1.0.0-rc.1 -> v1.0.0:** Release Candidate hardening and General Availability launch alongside the standalone AWS provider (`aws/v1.0.0`).

## Contributing

Contributions, bug reports, and resource provider PRs are warmly welcome. Open an issue to discuss new cloud resources or explore `pkg/` & `internal/` to see how reconcilers are structured.

## License & Open-Source Guarantee

**Apache 2.0** — Free and open-source forever, with no CLA required from contributors.
