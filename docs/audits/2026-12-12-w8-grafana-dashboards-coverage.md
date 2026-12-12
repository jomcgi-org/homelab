# Grafana dashboard coverage

The ConfigMap lists eleven dashboards. Grafana mounts it at the file provider’s path and provisions the Prometheus UID used by panel targets. The separate runbooks generator packages alert diagnostic pages. [kustomization.yaml](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L30) [kustomization.yaml](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L44) [grafana.yaml](../../projects/home-cluster/platform/grafana/resources/grafana.yaml#L134) [grafana.yaml](../../projects/home-cluster/platform/grafana/resources/grafana.yaml#L199) [dashboards.yaml](../../projects/home-cluster/platform/grafana/resources/dashboards.yaml#L2) [datasources.yaml](../../projects/home-cluster/platform/grafana/resources/datasources.yaml#L3)

## Panel and query inventory

All 244 interpolated targets also passed `promtool check rules` as temporary recording rules with the repository-pinned Prometheus 3.15.1 binary (6h window, 5m rate interval). [MODULE.bazel](../../MODULE.bazel#L278) [kustomization.yaml](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L33)

Each entry links to the first target expression and gives the panel ID and target count. Rows are layout containers. Syntax was checked with promql-parser 0.12.0 after substituting 5m for rate intervals, 5m for dashboard windows and sample strings for label variables. This check cannot establish series availability or vector join cardinality. [capacity.json](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L54)

### Capacity advisor

UID `capacity-advisor`, 4 layout rows, 17 content panels. [capacity-advisor.json](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L3) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L35)

- [7-day policy scorecard across all workloads (#101, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L139)
- [7-day exceedance rate by workload and policy (#102, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L199)
- [7-day average wasted headroom by workload and policy (#103, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L233)
- [Reviewer memory and prior budgets (#1, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L280)
- [Reviewer 6h exceedance rate (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L324)
- [Reviewer 6h wasted headroom (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L358)
- [Reviewer scored observations (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L392)
- [Reviewer Timestral forecast points at issue time (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L426)
- [Codex pod memory and due budgets (#301, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L473)
- [Codex 6h exceedance rate (#302, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L527)
- [Codex 6h wasted headroom (#303, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L561)
- [Codex scored observations (#304, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L595)
- [Codex pod memory and 30-minute forecast at issue time (#5, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L629)
- [Hindsight pod memory and due budgets (#401, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L686)
- [Hindsight 6h exceedance rate (#402, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L730)
- [Hindsight 6h wasted headroom (#403, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L764)
- [Hindsight scored observations (#404, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity-advisor.json#L798)

### Cluster capacity

UID `factory-capacity`, 4 layout rows, 18 content panels. [capacity.json](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L34)

- [Memory requested (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L54)
- [Memory free to schedule (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L120)
- [Memory in use (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L178)
- [CPU requested (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L244)
- [CPU free to schedule (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L310)
- [CPU in use (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L369)
- [Memory allocatable (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L435)
- [Largest memory gap (#9, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L493)
- [Memory limits (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L551)
- [CPU allocatable (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L617)
- [Pod slots used (#12, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L675)
- [Fullest root disk (#13, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L741)
- [Memory: allocatable, requested, in use (#15, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L820)
- [CPU: allocatable, requested, in use (#16, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L951)
- [Memory requested by node (#18, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1095)
- [CPU requested by node (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1162)
- [Memory free to schedule by node (#20, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1229)
- [Requests and use by namespace (#22, 6)](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1300)

### Cilium drops

UID `factory-cilium-drops`, 2 layout rows, 11 content panels. [cilium-drops.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L36)

- [Policy drops/s (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L46)
- [Policy drops (24h) (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L112)
- [All drops/s (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L170)
- [Hubble lost events/s (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L228)
- [Policy drops by source namespace (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L290)
- [Policy drops by destination (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L345)
- [Policy drops in the last hour (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L400)
- [Drops by reason (Hubble) (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L469)
- [Datapath drops by node and reason (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L524)
- [Flows by verdict (#12, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L579)
- [DNS responses by rcode (#13, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cilium-drops.json#L634)

### Cluster and nodes

UID `factory-cluster`, 4 layout rows, 19 content panels. [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L33)

- [Nodes ready (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L54)
- [Node pressure conditions (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L120)
- [Scrape targets down (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L182)
- [Pods not running (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L244)
- [Container restarts (1h) (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L306)
- [Workloads short of replicas (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L372)
- [CPU used (#9, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L447)
- [Memory working set (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L503)
- [Root filesystem used (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L559)
- [Network received (host NIC) (#12, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L615)
- [Network transmitted (host NIC) (#13, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L670)
- [Running pods (#14, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L725)
- [Memory by namespace (#16, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L793)
- [CPU by namespace (#17, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L848)
- [Top pods by memory (#18, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L903)
- [Restarts in the last 24h (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L959)
- [Pods not running (#20, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L1015)
- [CPU throttling (#21, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L1072)
- [Scrape targets (#23, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L1141)

### CloudNativePG

UID `factory-cnpg`, 3 layout rows, 16 content panels. [cnpg.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L37)

- [Instances (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L70)
- [Instances up (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L141)
- [Streaming replicas (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L199)
- [WAL receivers down (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L257)
- [Archive failures (24h) (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L319)
- [Fencing on (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L381)
- [Switchover required (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L443)
- [Replication lag (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L518)
- [Seconds since last WAL archived (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L573)
- [Last base backup age (#12, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L628)
- [Recovery window (#13, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L683)
- [Database size (#15, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L751)
- [WAL on disk (#16, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L806)
- [Commits (#17, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L861)
- [Backends (#18, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L916)
- [Instance memory (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L971)

### Egress DLP

UID `egress-scanning`, 4 layout rows, 21 content panels. [egress-scanning.json](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L42)

- [Scrape status (#1, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32)
- [Scrape targets up (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L89)
- [Detector (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L136)
- [Mode (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L176)
- [Checks in range (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L216)
- [Block findings in range (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L263)
- [Allowed share (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L311)
- [Coverage (#8, 0)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L346)
- [Checks by verdict (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L391)
- [Blocked share of checks (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L547)
- [Checks by route (#13, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L627)
- [Checks by source (#14, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L693)
- [Block findings by route (#15, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L759)
- [Block findings by source (#16, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L825)
- [Findings by rule and class (#18, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L904)
- [Report-only rules by route (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L955)
- [Report-only findings in range (#20, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L1006)
- [Handler latency p95 and p99 (#22, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L1068)
- [Detector failures by reason (#23, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L1174)
- [Checks without a verdict (#24, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L1225)
- [Findings by detector mode (#25, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L1352)

### Factory agents

UID `factory-agents`, 4 layout rows, 26 content panels. [factory-agents.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L39)

- [Worker pods running (#1, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L68)
- [Reviews in flight (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L110)
- [Review rounds per PR created (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L152)
- [Idle review rounds (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L194)
- [CPU by pool (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L266)
- [Memory by pool (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L306)
- [Memory against requests (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L346)
- [Largest pods by memory (#9, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L386)
- [Rounds started (#11, 4)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L439)
- [Review rounds per PR over 6 hours (#12, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L506)
- [Where work stops (#13, 5)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L555)
- [Runs claimed by agent (#14, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L631)
- [Retries and recoveries (#15, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L671)
- [Review events by disposition (#16, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L729)
- [Reviews started and completed (#18, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L782)
- [Findings by severity (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L831)
- [Findings by rule (#20, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L871)
- [Review sessions (#21, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L917)
- [Reviewer tokens per second (#22, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L957)
- [Review usage reported (#23, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L997)
- [Review task size p95 (#24, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1037)
- [Reviewer errors (#25, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1077)
- [Actor starts (#27, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1138)
- [Actor suspends (#28, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1177)
- [Actor restores (#29, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1216)
- [Actor lifecycle errors (#30, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1255)

### Factory delivery

UID `factory-delivery`, 4 layout rows, 31 content panels. [factory-delivery.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L38)

- [Grant state (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L46)
- [Access token expires in (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L104)
- [Token refresh failures (range) (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L170)
- [Actor JWT rejections (range) (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L232)
- [Grant refresh checks (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L294)
- [Token refreshes (#7, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L349)
- [Codex usage refreshes (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L422)
- [Relay requests by outcome (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L490)
- [Actor JWT rejections (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L545)
- [GitHub token mints (#12, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L600)
- [Runs claimed (range) (#14, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L668)
- [Results delivered (range) (#15, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L726)
- [Blocked (range) (#16, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L784)
- [Tick errors (range) (#17, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L846)
- [Writer epoch (#18, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L908)
- [Reassignments (range) (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L970)
- [Claims by outcome (#20, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1028)
- [kagent sends (#21, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1083)
- [Results by status (#22, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1138)
- [Heartbeats and event batches (#23, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1193)
- [Blocked, retries and cancellations (#24, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1257)
- [Tick errors by phase (#25, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1330)
- [PRs created (range) (#27, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1398)
- [Merged (range) (#28, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1456)
- [Ejected from merge queue (range) (#29, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1514)
- [Review rounds (range) (#30, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1576)
- [Pull request syncs (#31, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1634)
- [Review events (#32, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1689)
- [Merge queue (#33, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1744)
- [Session recoveries (#34, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1799)
- [itsaplan credential refusals (#35, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L1854)

### Hindsight memory

UID `factory-hindsight`, 4 layout rows, 18 content panels. [hindsight.json](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L43)

- [Scrape targets up (#1, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L68)
- [Operations in range (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L123)
- [Documents retained in range (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L165)
- [Retained without facts (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L207)
- [Operations by type (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L279)
- [Operations by outcome (#7, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L319)
- [Documents retained by outcome (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L359)
- [Operations by source (#9, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L399)
- [Operation p95 by type (#11, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L452)
- [Recall latency (#12, 3)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L492)
- [LLM calls by scope (#14, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L563)
- [Tokens per second (#15, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L603)
- [Tokens by model (#16, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L652)
- [LLM p95 by scope (#17, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L692)
- [HTTP requests by status class (#19, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L745)
- [Database pool (#20, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L785)
- [Process CPU (#22, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L834)
- [Process memory (#23, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/hindsight.json#L874)

### Mandoline analysis

UID `mandoline`, 0 layout rows, 14 content panels. [mandoline.json](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L41)

- [Active sessions (#1, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L113)
- [Calls (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L170)
- [Functional yield (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L227)
- [Usage mistakes (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L291)
- [Scoped find share (#5, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L355)
- [Graph-command share (#6, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L419)
- [Organic adoption per turn ($window rolling) (#7, 4)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L483)
- [Functional yield over time by role ($window rolling) (#8, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L561)
- [Skill progression over time ($window rolling) (#9, 4)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L612)
- [Subcommand mix over time ($window rolling) (#10, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L690)
- [Hindsight memory loop ($window rolling) (#11, 2)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L745)
- [Subcommand effectiveness in range (#12, 6)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L805)
- [Empty results by subcommand and language (#13, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L963)
- [Usage mistakes and failures by subcommand (#14, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L1013)

### Scotland connector usage

UID `scotland-connector`, 0 layout rows, 4 content panels. [scotland-connector.json](../../projects/home-cluster/platform/grafana/resources/dashboards/scotland-connector.json#L2) [registration](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L40)

- [Calls by tool (#1, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/scotland-connector.json#L33)
- [Calls by client class (#2, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/scotland-connector.json#L61)
- [Calls by outcome (#3, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/scotland-connector.json#L89)
- [P95 handling time by tool (#4, 1)](../../projects/home-cluster/platform/grafana/resources/dashboards/scotland-connector.json#L117)

## Alert coverage

For each alert predicate, the table identifies the panel target sharing the largest number of distinct metric names. The fraction counts shared names over names in the predicate. Ties favor an identical parsed expression, then shared words. Shared inputs alone do not establish parity of labels, aggregation, thresholds or firing duration. For example, Nodes ready sums across nodes while NodeNotReady evaluates each node for five minutes. [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L54) [nodes.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L147)

| Alert predicate | Shared inputs | Closest panel | Diagnostic page |
| --- | ---: | --- | --- |
| [FactoryCodexQuotaLow](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L9) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryCodexQuotaLow.json#L2) |
| [FactoryCodexQuotaExhausted](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L23) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryCodexQuotaExhausted.json#L2) |
| [FactoryCodexGrantNotReady](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L42) | 1/1 | [Grant state](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L46) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryCodexGrantNotReady.json#L2) |
| [FactoryCodexQuotaReadingStale](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L63) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryCodexQuotaReadingStale.json#L2) |
| [BosunDiscordGatewayDisconnected](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L4) | 1/2 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/BosunDiscordGatewayDisconnected.json#L2) |
| [BosunDiscordBridgeMissing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L15) | 1/1 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/BosunDiscordBridgeMissing.json#L2) |
| [FactoryConnectorNoWriter](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L15) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryConnectorNoWriter.json#L2) |
| [FactoryConnectorWriterFlapping](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L35) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryConnectorWriterFlapping.json#L2) |
| [FactoryGuardedPushProbeFailed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L4) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryGuardedPushProbeFailed.json#L2) |
| [FactoryGuardedPushCleanupOverdue](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L14) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryGuardedPushCleanupOverdue.json#L2) |
| [FactoryPlannerBreakerOpen](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L35) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryPlannerBreakerOpen.json#L2) |
| [FactoryReaperFailing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L52) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryReaperFailing.json#L2) |
| [FactoryReaperMissing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L63) | 1/1 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryReaperMissing.json#L2) |
| [FactoryItsaplanOutage](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L74) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryItsaplanOutage.json#L2) |
| [FactoryIdleRoundsParked](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L8) | 1/1 | [Idle review rounds](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L194) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryIdleRoundsParked.json#L2) |
| [FactoryMergeQueueNeedsPerson](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L24) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryMergeQueueNeedsPerson.json#L2) |
| [FactoryKagentSendRefused](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L38) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryKagentSendRefused.json#L2) |
| [FactoryUnresolvedPRCreate](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L5) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryUnresolvedPRCreate.json#L2) |
| [FactoryConnectorStalled](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L19) | 1/2 | [Organic adoption per turn ($window rolling)](../../projects/home-cluster/platform/grafana/resources/dashboards/mandoline.json#L483) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryConnectorStalled.json#L2) |
| [FactoryNoRunnableWork](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L40) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryNoRunnableWork.json#L2) |
| [FactoryWorkerWaitNotHolding](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L61) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryWorkerWaitNotHolding.json#L2) |
| [FactoryStuckTurnDeleteRefused](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L77) | 1/1 | [Where work stops](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L591) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryStuckTurnDeleteRefused.json#L2) |
| [FactorySessionDeletesRefused](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L91) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactorySessionDeletesRefused.json#L2) |
| [FactoryRecoveryHoldUnattested](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L106) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryRecoveryHoldUnattested.json#L2) |
| [FactoryHealthUnhealthy](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L23) | 1/2 | [Scrape targets down](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L182) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryHealthUnhealthy.json#L2) |
| [FactoryHealthStale](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L48) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryHealthStale.json#L2) |
| [SemgrepSyncFailed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync.yml#L9) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/SemgrepSyncFailed.json#L2) |
| [FactorySessionMergeUnclosed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge.yml#L9) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactorySessionMergeUnclosed.json#L2) |
| [KagentSuspendTimedOut](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L22) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/KagentSuspendTimedOut.json#L2) |
| [KagentSessionsWedged](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L54) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/KagentSessionsWedged.json#L2) |
| [AteActorSuspendFailed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L83) | 1/1 | [Actor suspends](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1177) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/AteActorSuspendFailed.json#L2) |
| [IntsecPoolNoAcceptedSend](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L98) | 0/5 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/IntsecPoolNoAcceptedSend.json#L2) |
| [FactoryReviewSessionDeletesFailing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes.yml#L4) | 1/1 | [Reviewer errors](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1086) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryReviewSessionDeletesFailing.json#L2) |
| [FactoryReviewerGitHubFailing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github.yml#L4) | 1/1 | [Reviewer errors](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1077) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryReviewerGitHubFailing.json#L2) |
| [ReviewerGitHubQuotaLow](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota.yml#L7) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ReviewerGitHubQuotaLow.json#L2) |
| [FactoryReviewStarved](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved.yml#L8) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryReviewStarved.json#L2) |
| [HomeAssistantBackupStale](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups.yml#L4) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/HomeAssistantBackupStale.json#L2) |
| [ArgoCDAppStuck](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L16) | 0/3 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDAppStuck.json#L2) |
| [ArgoCDAppMetricsMissing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L45) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDAppMetricsMissing.json#L2) |
| [ArgoCDHealerCovering](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L61) | 1/3 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDHealerCovering.json#L2) |
| [ArgoCDHealFailed](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L74) | 1/3 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDHealFailed.json#L2) |
| [FactoryEgressIPChanged](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L17) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryEgressIPChanged.json#L2) |
| [CloudflareCredentialRefused](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L45) | 0/3 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CloudflareCredentialRefused.json#L2) |
| [CNPGBackupRetentionExceeded](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L27) | 1/1 | [Recovery window](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L683) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CNPGBackupRetentionExceeded.json#L2) |
| [CNPGBackupFailed](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L41) | 1/2 | [Last base backup age](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L628) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CNPGBackupFailed.json#L2) |
| [CNPGBackupStale](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L62) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CNPGBackupStale.json#L2) |
| [CNPGWALArchiveStuck](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L73) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CNPGWALArchiveStuck.json#L2) |
| [CNPGReplicaMissing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L85) | 1/2 | [Seconds since last WAL archived](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L573) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CNPGReplicaMissing.json#L2) |
| [ContainerMemoryNearLimit](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L4) | 1/2 | [Requests and use by namespace](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1324) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ContainerMemoryNearLimit.json#L2) |
| [ContainerOOMKilled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L16) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ContainerOOMKilled.json#L2) |
| [CPURequestAboveUse](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L18) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CPURequestAboveUse.json#L2) |
| [CPURequestsBlockScheduling](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling.yml#L7) | 3/5 | [CPU requested by node](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1162) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/CPURequestsBlockScheduling.json#L2) |
| [WorkerPoolCPUThrottled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L25) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/WorkerPoolCPUThrottled.json#L2) |
| [SandboxCPUThrottled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L38) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/SandboxCPUThrottled.json#L2) |
| [EgressScanDetectorFailing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L8) | 1/1 | [Detector failures by reason](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L1174) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/EgressScanDetectorFailing.json#L2) |
| [EgressScanBlockSpike](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L19) | 1/1 | [Block findings by route](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L759) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/EgressScanBlockSpike.json#L2) |
| [EgressScanCapacityLimited](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L30) | 1/1 | [Allowed share](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L311) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/EgressScanCapacityLimited.json#L2) |
| [EgressScanScrapeDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L42) | 1/1 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/EgressScanScrapeDown.json#L2) |
| [EtcdSnapshotStale](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L4) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/EtcdSnapshotStale.json#L2) |
| [EtcdSnapshotMetricsMissing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L15) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/EtcdSnapshotMetricsMissing.json#L2) |
| [GarageNodeDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L4) | 1/2 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/GarageNodeDown.json#L2) |
| [GarageClusterUnhealthy](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L15) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/GarageClusterUnhealthy.json#L2) |
| [GarageResyncErrors](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L26) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/GarageResyncErrors.json#L2) |
| [GaragePodRestarting](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L38) | 1/1 | [Restarts in the last 24h](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L959) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/GaragePodRestarting.json#L2) |
| [AteFilesystemFilling](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L10) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/AteFilesystemFilling.json#L2) |
| [AteFilesystemCritical](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L23) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/AteFilesystemCritical.json#L2) |
| [GarageS3ServerErrors](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L40) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/GarageS3ServerErrors.json#L2) |
| [NodeDiskFilling](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L68) | 2/2 | [Fullest root disk](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L741) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeDiskFilling.json#L2) |
| [NodeDiskCritical](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L89) | 2/2 | [Fullest root disk](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L741) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeDiskCritical.json#L2) |
| [NodeDiskPressure](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L111) | 1/2 | [Node pressure conditions](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L120) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeDiskPressure.json#L2) |
| [PodsUnschedulable](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L132) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/PodsUnschedulable.json#L2) |
| [NodeNotReady](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L147) | 1/1 | [Nodes ready](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L54) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeNotReady.json#L2) |
| [NodeMemoryPressure](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L158) | 1/1 | [Node pressure conditions](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L120) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeMemoryPressure.json#L2) |
| [NodePIDPressure](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L169) | 1/1 | [Node pressure conditions](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L120) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodePIDPressure.json#L2) |
| [NodeMemoryHigh](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L180) | 2/2 | [Memory working set](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L503) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeMemoryHigh.json#L2) |
| [ClaudeScratchCleanupFailed](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L191) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/ClaudeScratchCleanupFailed.json#L2) |
| [NodeIOStalled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L201) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/NodeIOStalled.json#L2) |
| [OtelExportFailing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L4) | 0/3 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/OtelExportFailing.json#L2) |
| [OtelExportVolumeHigh](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L18) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/OtelExportVolumeHigh.json#L2) |
| [OtelSpansDiscarded](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L29) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/OtelSpansDiscarded.json#L2) |
| [PrometheusRuleEvaluationFailures](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L7) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/PrometheusRuleEvaluationFailures.json#L2) |
| [PrometheusMemoryNearLimit](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L23) | 1/2 | [Requests and use by namespace](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L1324) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/PrometheusMemoryNearLimit.json#L2) |
| [AlertRelayDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L4) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/AlertRelayDown.json#L2) |
| [AlertNotificationsFailing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L16) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/AlertNotificationsFailing.json#L2) |
| [AlertmanagerScrapeDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L26) | 1/1 | [Scrape targets down](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L182) | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/AlertmanagerScrapeDown.json#L2) |
| [WorkloadUnavailable](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L11) | 0/1 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/WorkloadUnavailable.json#L2) |
| [PodCrashLooping](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L23) | 0/2 | No shared metric | [graph/check](../../projects/home-cluster/platform/grafana/resources/runbooks/PodCrashLooping.json#L2) |
| [ScrapeTargetDown (staged)](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L11) | 0/1 | No shared metric | No same-name file |
| [ScrapeJobMissing (staged)](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L22) | 1/1 | [Scrape status](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L32) | No same-name file |

## Prioritized remediation and regression criteria

The ratchet resolves local factory metric names and recording rules and pins the Codex refresh target by title. It scans text for names, so a wrong label matcher on a valid metric can pass. Runbook coverage separately checks README entries, files, mounts and annotation URLs. [ratchets.sh](../../bazel/tools/ci/ratchets.sh#L16) [dashboard_metrics.py](../../bazel/tools/ci/dashboard_metrics.py#L100) [dashboard_metrics.py](../../bazel/tools/ci/dashboard_metrics.py#L116) [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L370)

1. **P1 — Preserve node identity during incident diagnosis.** Add a per-node readiness view alongside the aggregate. With two ready nodes and one unready node, verify that the unhealthy node can be identified and matches the alert label after five minutes. [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L54) [nodes.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L148)
2. **P2 — Exercise each provisioned target.** Compare registered paths with dashboard files, require unique UIDs and panel IDs, and parse interpolated expressions for every supported window. Removing one registration or introducing an invalid range selector should fail the check. The existing substrate test searches four operation substrings, and the viewer smoke test exercises datasource listing. [kustomization.yaml](../../projects/home-cluster/platform/grafana/resources/kustomization.yaml#L33) [substrate_dashboard_test.py](../../projects/home-cluster/platform/grafana/resources/substrate_dashboard_test.py#L5) [viewer_read.py](../../projects/home-cluster/platform/grafana/tests/viewer_read.py#L60)
3. **P2 — Verify diagnostic intent for uncovered alerts.** For each zero-overlap entry above, record whether the runbook alone serves diagnosis or add a panel. For intended mirrors, use firing and recovery series to compare entity labels and boundary values. Annotation presence and selected runbook binding tests cover narrower properties. [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L414) [runbook_actions_test.py](../../projects/home-cluster/platform/grafana/resources/runbook_actions_test.py#L86)
4. **P2 — Detect loss of the lifecycle error panel.** The substring test for “error” can succeed on the successful create target’s empty error_type matcher. Assert distinct panel IDs and parse the nonempty error matcher. Deleting Actor lifecycle errors should fail that test. [substrate_dashboard_test.py](../../projects/home-cluster/platform/grafana/resources/substrate_dashboard_test.py#L12) [factory-agents.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1138) [factory-agents.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1255)
5. **P2 — Define idle-period ratio behavior.** The review-round ratios divide by increases that can be zero. Exercise windows with zero creations, zero rounds and positive counts. Require an explicit no-activity display for undefined ratios and the expected quotient when the denominator is positive. [factory-agents.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L152) [factory-agents.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L194)

## Boundaries and interpretation

Three ready nodes already turn the stat green. With four nodes and one unready, the stat can therefore stay green while NodeNotReady fires. The fixed threshold and summed readiness are distinct from the per-node predicate. [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L54) [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L77) [nodes.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L148)
The zero-target Coverage panel intentionally displays text. Both dashboard navigation links resolve to provisioned UIDs. [egress-scanning.json](../../projects/home-cluster/platform/grafana/resources/dashboards/egress-scanning.json#L345) [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L25) [capacity.json](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L2) [capacity.json](../../projects/home-cluster/platform/grafana/resources/dashboards/capacity.json#L25) [cluster.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cluster.json#L2)
The alert comparison follows the rollout test’s rule discovery and compares direct metric names. The final two rows cover staged scrape rules separately. Recording-rule expansion, interpolation against real label values, scraped samples and UI rendering remain unverified. [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L274) [scrape.yml](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L5) [cnpg.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L26) [cnpg.json](../../projects/home-cluster/platform/grafana/resources/dashboards/cnpg.json#L70)
