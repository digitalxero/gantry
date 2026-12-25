# Gantry design study

**[Open the Beacon admin console](../dist/console.html)** to explore a nine-cluster demo after building. The public site and console default to Beacon.

### Select destinations with YAML

[Open the Shipping example](../dist/shipping.html) or choose **Targets → Explore Shipping example** in Beacon. It has a separate nine-cluster inventory and history. This sample treats `project` as an optional label, available before selection. Teams and permissions stay independent.

1. Expand **dev-1**. It reads shared values from `lab-v2` and service defaults from `lab`. Open **Excluded** to see why `dev-2` misses the selector.
2. Choose **All lab**. The third cluster matches, but the example has no Tracking service file for its `edge` type. The release is blocked. Choose **Tracking · lab** to review a release to both workers.
3. Choose **Edit YAML** to try either [the two-key Tracking selector](../examples/shipping/tracking-targets.yaml) or [the full nonprod cluster selector](../examples/shipping/nonprod-targets.yaml). Changes preview immediately. **Apply YAML** updates the filter chips. **Review deployment** is a separate step.
4. Choose **Import Argo CD** to paste cluster rules or use the included matrix example. Only the cluster label requirements are imported. The parser runs in your browser. It does not evaluate templates or read Git.

These are also valid selector fragments for the Go hub. The hub needs its own cluster inventory and project rule. See [how Shipping targeting works](../design/operating-model.md#shipping-example) for the membership rules and file assumptions.

### Deploy one app to dev

1. In **Clusters**, click **Deploy** beside `environment=dev`, or type `environment=dev` in the filter bar and press Enter. The group contains `dev-0`, `dev-1` and `dev-2`.
2. With a filter active, **Application revisions** shows the running commit on each matching cluster. Choose **Deploy** on any app row or use **Deploy app** above the list.
3. Pick an app and a Git revision. Check the matching clusters and the six exclusions. Choose **Deploy to 3 clusters**. The receipt links to the app and delivery history.

Try adding `team=shipping` to narrow dev to two clusters, or `cluster=dev-1` for just one. Different keys must all match. Repeated values for one key are alternatives. You can paste multiple filters together, remove a chip with its ×, or use Backspace in an empty field.

Use **Group by** to organize clusters and apps by any discovered label. Use the pencil on a cluster row to edit its labels. Gantry supplies `cluster`, `region` and `provider`. The map, inventories, deliveries and audit log share filters. A filter selects destinations for a single deployment. Future label edits update membership, without redeploying an earlier release.

### Compare designs

**[Open the standalone prototype](../dist/gantry.html)** in a browser after building. It runs offline, with no server, real credentials or cluster access. Use the bottom bar to change designs or move between the website and console. **Compare designs** shows the marks, type and palettes together.

| Design | Website | Console |
| --- | --- | --- |
| **A / Yard** | Aim the crane at a ship and load a container. | Filter the inventory or use Shipyard to deploy to nine clusters across three docks. |
| **B / Beacon** | A panoramic port at blue hour | Select a location to inspect its controller, apps and health. |
| **C / Relay** | Send a test push down the conveyor. | Follow development, staging and production on a board. |
| **D / Draft** | Toggle the layers in a controller blueprint. | Start in the chart diff with the affected fields visible. |

### Try the incident

1. Open **Upgrades** for `staging-us`. Compare 3.4.8 to 4.0.0 and inspect the removed `SERVER_PORT` and `SESSION_STORE` bindings.
2. Choose **Pin both variables**, review the remaining label change and choose **Upgrade 1 cluster**. Check the eight excluded clusters.
3. Complete the rollout, or select **Simulate a failed readiness check** to see automatic rollback. Inspect **Audit log**.
4. In **Deliveries**, send a push to the initially paused `dev-au`. Resume and replay it. In **Access**, switch teams and see which controls change.

Within each file, the four designs share the same demo state. It is saved in browser storage where available and otherwise lasts for the current session. Use **Demo → Reset fleet** to start over. A narrow screen puts console navigation under the menu button. Press `/` in the console for search.

### Local tasks

Use Node 24, npm and Task for the study. The first build installs the pinned dependencies. The resulting HTML contains the fonts, illustrations, scripts and sample data.

| Command | Result |
| --- | --- |
| `task prototype` | [Beacon console](../dist/console.html), [Shipping targeting](../dist/shipping.html), [offline prototype](../dist/gantry.html), [embedded dev example](../dist/inline.html), [embedded Shipping example](../dist/shipping-inline.html) and [brand kit](../dist/gantry-brand-kit.zip) |
| `task browser` | Install Playwright Chromium if it is missing. |
| `task test:ui` | Build the study and run offline UI journeys, layout checks and targeted accessibility tests. |
| `task screenshots` | Capture the four homepages in desktop and phone layouts under `test-results/study`. |

### Design and scope

- [Identity notes and layouts](../design/directions.md) and [artwork prompts](../design/artwork.md)
- [Recommended operating model and acceptance tests](../design/operating-model.md)
- [Demo state and chart fixtures](../prototype/model.ts)

The study simulates identity, team permissions, chart rendering, event delivery and failover entirely in the browser. It does not authenticate users, operate a broker, run Helm or contact Kubernetes. All named controller versions describe fictional test fixtures.

Source artwork includes original SVG marks, custom drawings and generated industrial scenes. Typography is bundled through Fontsource, icons through Lucide and geography through Natural Earth’s land data in world-atlas. The standalone build embeds dependency license notices.
