# Running migrator as a Kubernetes Job, Helm Hook, Init Container, or CI Step

Use migrator's **one-shot CLI mode** to run multi-tenant database migrations inside ephemeral workloads without running a long-lived HTTP server.

## Files in this directory

| File | Purpose |
| --- | --- |
| `postgres-demo.yaml` | Self-contained PostgreSQL demo with seeded `acme`/`globex` tenants, `migrator.yaml`, and sample migrations |
| `migrator-job.yaml` | `batch/v1` Job running `migrator apply` with `--output json` and `--termination-log` |
| `helm-pre-upgrade-job.yaml` | Helm `pre-install,pre-upgrade` hook template |
| `app-with-init-container.yaml` | App Deployment gated by `migrator validate` and `migrator status --strict` init containers |

## 1. Run locally on Minikube

```bash
kubectl create ns migrator-demo
kubectl apply -n migrator-demo -f postgres-demo.yaml
kubectl rollout status -n migrator-demo deployment/postgres-demo --timeout=120s

# Apply migrations as a Kubernetes Job
kubectl apply -n migrator-demo -f migrator-job.yaml
kubectl wait -n migrator-demo --for=condition=complete job/migrator-apply --timeout=120s

# Structured JSON output on stdout
kubectl logs -n migrator-demo job/migrator-apply | jq .

# Compact JSON summary for Kubernetes Operators / controllers (<4KB)
kubectl get pod -n migrator-demo -l job-name=migrator-apply \
  -o jsonpath='{.items[0].status.containerStatuses[0].state.terminated.message}' | jq .

# Gate an application Deployment behind validate + status --strict init containers
kubectl apply -n migrator-demo -f app-with-init-container.yaml
kubectl rollout status -n migrator-demo deployment/demo-app --timeout=120s

# Clean up
kubectl delete ns migrator-demo
```

## 2. Helm pre-install / pre-upgrade hook

Copy `helm-pre-upgrade-job.yaml` into your chart's `templates/` directory. Helm executes it before installing or upgrading your app (`helm.sh/hook-weight: "-5"`) and automatically deletes previous succeeded hook Jobs (`before-hook-creation,hook-succeeded`).

## 3. Init containers

`app-with-init-container.yaml` uses `validate` + `status --strict` as a read-only readiness gate (safe for multi-replica Deployments). For single-replica setups or when relying on migrator's DB-level concurrency lock (`lockTimeout`), you can run `apply --version-name <tag>` in an init container directly.

## 4. GitHub Actions workflow step

```yaml
- name: Validate migration checksums
  run: |
    docker run --rm \
      -v "${{ github.workspace }}:/data:ro" \
      -e MIGRATOR_YAML=/data/migrator.yaml \
      ghcr.io/lukaszbudnik/migrator:latest \
      validate --output json

- name: Apply migrations
  run: |
    docker run --rm \
      -v "${{ github.workspace }}:/data:ro" \
      -e MIGRATOR_YAML=/data/migrator.yaml \
      ghcr.io/lukaszbudnik/migrator:latest \
      apply --version-name "${{ github.sha }}" --output json
```

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success (or idempotent no-op) |
| `1` | Runtime error, partial/failed tenant summary, health down, or `status --strict` drift |
| `2` | Invalid CLI flags, arguments, or config error |
| `3` | Checksum validation failed (`validate` or `ErrChecksumMismatch`) |
| `4` | Database lock timeout or lock already held |
| `130` | Interrupted by `SIGINT` / `SIGTERM` |
