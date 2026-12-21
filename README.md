# Karnadhar (`kd`)

> **Declarative YAML orchestration for cloud infrastructure.**

[![GitHub Release](https://img.shields.io/github/v/release/adu013/karnadhar)](https://github.com/adu013/karnadhar/releases)
[![Status](https://img.shields.io/badge/Status-Active%20Development-orange)](#roadmap)
[![Go Version](https://img.shields.io/badge/Go-1.25-%2300ADD8?logo=go)](https://go.dev/dl/)
[![Go Reference](https://img.shields.io/badge/go.dev-reference-007d9c?style=flat-square&logo=go&logoColor=white%22)](https://go.dev/doc/#references)
[![License](https://shields.io/badge/license-Apache%202-blue)](LICENSE)

**Karnadhar** (Sanskrit for *"helmsman"*) is a lightweight, open-source Infrastructure-as-Code CLI written in Go. Declare your cloud architecture in clean YAML manifests, preview live diffs directly against your cloud provider, and keep an immutable, human-readable audit trail of every change.

## Principles

* **Clean, Familiar YAML:** Describe your infrastructure in concise `.kd.yaml` files that read like clear documentation.
* **Live Cloud Truth:** Every `plan` and `migrate` queries live cloud APIs directly, reconciling reality with your desired specification.
* **Automatic Dependency Graph:** Reference outputs across resources (`${VPC.main.id}`, `${Subnet.public-1.id}`) and Karnadhar orders creation and reverse teardown automatically.
* **Human-Readable Audit Ledger:** Every change is recorded in plain, timestamped CSV files (`<UTC>-update.csv`, `<UTC>-state.csv`, `applied.csv`)—easy to inspect in Git, terminal tools, or spreadsheets.

## Quickstart

### 1. Install
```bash
go install github.com/adu013/karnadhar@latest
```
*(Or build from source: `git clone https://github.com/adu013/karnadhar.git && cd karnadhar && go install .`)*

Ensure your AWS credentials are configured in your environment (`aws configure` or `AWS_PROFILE`).

### 2. Initialize a Project
```bash
mkdir my-infra && cd my-infra
```

Configure your target environment in `config.yaml`:
```yaml
project: demo-app
environment: dev
region: ap-southeast-2
```

### 3. Declare Your Infrastructure (`stack.kd.yaml`)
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
  vpcId: "\${VPC.demo-app-dev-vpc.id}"
  cidrBlock: 10.0.1.0/24
  availabilityZone: ap-southeast-2a
  mapPublicIpOnLaunch: true
---
kind: EC2Instance
name: demo-app-dev-web-1
spec:
  imageId: ami-0b987af074c2b722b
  instanceType: t3.micro
  subnetId: "\${Subnet.demo-app-dev-public-subnet-1.id}"
  userData: |
    #!/bin/bash
    echo "Hello from Karnadhar!" > /var/tmp/karnadhar.txt
```

### 4. Preview, Apply & Teardown
```bash
# Preview changes against live cloud state
karnadhar plan

# Reconcile infrastructure & record CSV audit logs
karnadhar migrate

# Inspect applied migration history
karnadhar status

# Tear down managed resources in reverse dependency order
karnadhar destroy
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


## Supported Resources (`v0.7.0`)

| Provider | Kind | Status | Key Spec Fields |
| :--- | :--- | :--- | :--- |
| **AWS** | `S3Bucket` | Available | `acl`, `versioning` |
| **AWS** | `VPC` | Available | `cidrBlock`, `enableDnsHostnames`, `enableDnsSupport` |
| **AWS** | `Subnet` | Available | `vpcId`, `cidrBlock`, `availabilityZone`, `mapPublicIpOnLaunch` |
| **AWS** | `EC2Instance` | Available | `imageId`, `instanceType`, `subnetId`, `keyName`, `userData`, `securityGroupIdsCsv` |
| **AWS** | `RDSInstance` | Available | `engine`, `instanceClass`, `allocatedStorage`, `subnetIdsCsv`, `masterPasswordEnv` |
| **AWS** | `InternetGateway` | Available | `vpcId` |
| **AWS** | `RouteTable` | Available | `vpcId`, `destinationCidrBlock`, `gatewayId`, `subnetIdsCsv` |
| **AWS** | `SecurityGroup` | Available | `vpcId`, `description`, `ingress`, `ingressRules` |

## Audit & State Ledger

Every `migrate` or `destroy` writes plain-text audit records inside `migrations/`:

* `<UTC>-update.csv` — Exact `CREATE`, `UPDATE`, or `DELETE` actions executed, actor, and timestamp.
* `<UTC>-state.csv` — Point-in-time snapshot of live cloud resource IDs (`vpc-...`, `subnet-...`, `i-...`).
* `applied.csv` — Append-only history of applied migration batches.

## Roadmap

* [x] **v0.1:** Core DAG reconciliation engine, CSV audit ledger, AWS `S3Bucket`
* [x] **v0.2:** `VPC` and `Subnet`
* [x] **v0.3:** `EC2Instance`
* [x] **v0.4:** `RDSInstance`
* [x] **v0.5:** `InternetGateway` and `RouteTable`
* [x] **v0.6:** `SecurityGroup`
* [x] **v0.7:** Zero-config S3 remote audit backend & `If-None-Match` distributed locking
* [x] **v0.8:** Live cloud adoption (`karnadhar adopt` — import existing cloud resources into `.kd.yaml`)
* [ ] **v1.0:** Multi-cloud provider modules (`karnadhar-providers` for GCP, Azure, and DigitalOcean)

## Contributing

Contributions, bug reports, and resource provider PRs are warmly welcome. Open an issue to discuss new cloud resources or explore `internal/provider/aws/` to see how reconcilers are structured.

## License & Open-Source Guarantee

**100% Apache 2.0** — Free and open-source forever, with no CLA required from contributors.
