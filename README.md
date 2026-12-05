# Karnadhar (`kd`)

> **Kubernetes-style YAML orchestration for AWS — zero HCL, zero state-file pain.**

**Karnadhar** (Sanskrit for *"helmsman"*) is a lightweight, opinionated, open-source Infrastructure-as-Code CLI written in Go. It brings declarative Kubernetes-style YAML manifests and live API reconciliation to cloud infrastructure—with automatic S3 audit history and zero `.tfstate` files to manage.

---

## Why Karnadhar?

* **Plain YAML, No HCL:** Define cloud resources in clean `.kd.yaml` manifests familiar to any Kubernetes engineer.
* **Stateless Live Diffing:** Reconciles directly against live cloud APIs instead of maintaining brittle local state files.
* **Zero-Config Team History & Locking:** Set `project:` in `config.yaml` and `kd` automatically bootstraps a private S3 bucket for distributed locking (`If-None-Match`) and immutable audit logs (`kd history`).

---

## License & Open-Source Guarantee

**100% Apache 2.0** — Free and open-source forever.  
Karnadhar will never adopt BSL, SSPL, or proprietary source-available licenses, and requires no CLA from contributors.


