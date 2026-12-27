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

## 4. Argo CD `PreSync` hook

With GitOps deployments in Argo CD, run `migrator apply` as a `PreSync` hook Job before application manifests roll out:

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: migrator-presync
  annotations:
    argocd.argoproj.io/hook: PreSync
    argocd.argoproj.io/hook-delete-policy: BeforeHookCreation
spec:
  backoffLimit: 2
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migrator
          image: ghcr.io/lukaszbudnik/migrator:latest
          args: ["apply", "--version-name", "v5.0.1", "--output", "json", "--termination-log", "/dev/termination-log"]
          volumeMounts:
            - name: config
              mountPath: /data
      volumes:
        - name: config
          configMap:
            name: migrator-config
```

Argo CD waits for the `PreSync` Job to exit `0` before syncing your Deployment, and automatically replaces the previous Job on the next sync (`BeforeHookCreation`).

## 5. GitHub Actions workflow step

Use the official Composite Action (see [docs/github-action.md](../../docs/github-action.md) for all inputs, outputs, and cloud-auth recipes):

```yaml
- name: Validate migration checksums
  uses: lukaszbudnik/migrator@v5
  with:
    command: validate
    config: migrator.yaml

- name: Apply migrations
  uses: lukaszbudnik/migrator@v5
  with:
    command: apply
    config: migrator.yaml
    version-name: ${{ github.sha }}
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
