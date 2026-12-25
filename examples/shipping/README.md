# Shipping across two environments

Run `task sandbox:shipping`. It uses the local [Hub](hub.yaml), [Controller](controller.yaml) and [sample Git tree](repository) with a temporary database, repository and Kubernetes API. The external URL in the binding is a placeholder. The sandbox replaces it with a local path.

1. Sign in with the printed operator token. In **Clusters**, group by `project`. All three destinations share `lab`.
2. Enter `project=lab cluster_type=worker` or paste [the equivalent YAML](tracking-targets.yaml) into **Selector YAML**. Only `dev-0` and `dev-1` match. The hub applies the same selector to signed pushes for `tracking`.
3. In **Applications**, select **Deploy tracking**, paste the printed Git commit, and inspect the review. Approve the two workers. The edge cluster stays untouched.

| Destination | Raw environment | Derived project | Type | Receives tracking |
| --- | --- | --- | --- | --- |
| dev-0 | lab | lab | worker | Yes |
| dev-1 | lab-v2 | lab | worker | Yes |
| dev-2 | lab-v2 | lab | edge | No |

For `dev-1` the controller reads these five inputs in order. Each file sets a different `message` to demonstrate precedence.

1. [Environment](repository/shared/envs/lab-v2/values.yaml)
2. [Cluster](repository/shared/envs/lab-v2/values_dev-1.yaml)
3. [Global defaults](repository/defaults/global.yaml)
4. [Project defaults](repository/defaults/lab.yaml)
5. [Service overrides](repository/services/worker/tracking/values_lab.yaml)

The final ConfigMap includes `environment=lab-v2`, `project=lab` and `destination=dev-1`. The final file supplies the message. A missing path fails that job before any Kubernetes write. The alpha uses one Git commit for the chart and all five files.

The [broader nonproduction selector](nonprod-targets.yaml) illustrates a raw allowlist independent of project derivation. Adding a new environment ending in `-v2` can expand a project selector. Include an explicit environment requirement when membership must stay within an allowlist. Role grants and production classification are configured separately.
