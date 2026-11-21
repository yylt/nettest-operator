# EKS 基础网络测试模板

依据工作区[网络测试矩阵](../../../docs/2026-11-13-eks-network-test-matrix.md)，使用现有 `TestTarget` / `HTTPSource` API。第一版提供基础 HTTP 路径及 Local 对照，其余项目见[覆盖索引](coverage.md)。**模板尚未在真实集群验收；离线测试通过不代表网络、认证或业务通过。**

## 拓扑与文件

- 管理集群：已有 operator、CRD；测试 CR、连接 Secret 和参数 ConfigMap 位于 `network-tests`。
- 被测集群：两个不同节点 A/B。P/H 单副本探针均固定 A，P/H 客户端分别固定 A/B。
- 外部执行集群：独立于被测集群，H Job 固定在一个具备目标 NodeIP/VIP/FIP 路由的节点。外部 N07/N08/N09/N10 在同一个 HTTPSource Job 顺序执行，保持来源一致。
- P/H 后端分别监听 18080/18081，Service 端口均为 80，NodePort 自动分配。H 端口须事先确认无冲突。

| 入口 | 内容 |
|---|---|
| [base](base/kustomization.yaml) | 一个 TestTarget、五个 HTTPSource 和参数 ConfigMap；不建议直接 apply |
| [cluster](overlays/cluster/kustomization.yaml) | 默认 Cluster：32 条 P/H 路径子用例 |
| [local](overlays/local/kustomization.yaml) | 同样 32 条；两个 Service 改 Local，外部 N07 无本地后端应连接失败，N08 有本地后端应成功 |
| [vip](overlays/vip/kustomization.yaml) | Cluster 基础上增加 N09 外部 VIP 和 N12 后端节点 VIP，共 36 条 |
| [fip](overlays/fip/kustomization.yaml) | VIP 场景再增加 N10 外部 FIP，共 38 条 |
| [结果模板](result-template.yaml) | 手工记录环境、证据、分层结论及清理结果，不参与渲染 |
| [离线校验](validate_test.go) | 渲染、CRD、资源依赖、请求绑定与 CEL 断言校验 |

四个 overlay 都引用 base，互斥执行，使用相同资源名。VIP/FIP overlay 不创建 VIP、FIP 或任何 IaaS 资源，也不推导 C1–C5 环境。执行前记录实际 CNI、内置 Cilium 版本、FIP 状态、Pod 出口和物理宿主关系；A/B 是不同节点不代表跨物理宿主。

## 配置

从仓库根目录执行下列命令。先编辑模板，再渲染检查，不要直接应用示例地址。

1. 在[参数文件](base/settings.yaml)填写 `nodeA`、`nodeB`、`externalNode`（实际 `kubernetes.io/hostname` 标签值）。`nodeAName` 填 A 的实际 Node 对象名（用于校验响应的 `spec.nodeName`；可能与 hostname 标签不同）。`nodeAExpression` / `nodeBExpression` 是带单引号的节点名 CEL 字符串；`nodeAIPExpression` / `nodeBIPExpression` 填实际可路由 NodeIP，同样保留 CEL 引号。示例使用文档保留地址，不能用于执行。Kustomize replacements 会同步后端/来源调度、输出与节点身份断言。
2. 在[目标模板](base/target.yaml)替换 Python 镜像为已验证可拉取的固定版本；示例为 `python:3.13.11-alpine3.23`。镜像位于 CR 内嵌 manifest，Kustomize 常规 `images` 不会自动替换它。探针脚本通过 ConfigMap 挂载，仅依赖 Python 标准库，返回 Pod、节点、网络模式、接收源 IP 和请求标识。P/H 均设置 requests/limits 和 readinessProbe。
3. 使用 VIP/FIP 场景时，在[目标模板](base/target.yaml)的 `spec.outputs.vip.expression` / `fip.expression` 填真实地址（CEL 字符串）。执行前检查 VIP 所在节点、Service 前端支持与 FIP 映射。当前 URL 拼接模板面向 IPv4；IPv6 需修改 URL 方括号及探针监听后另行验证。
4. 按实际 Raptor 网络填写 TestTarget `spec.namespace.annotations`，以及[来源模板](base/sources.yaml)内 P 来源的 `spec.environment.namespace.annotations`；如产品要求 Pod 网络注解，也填写后端 `manifest.metadata.annotations` 和来源 `jobTemplate.spec.template.metadata.annotations`。不猜测网络注解键值。H 使用 `ClusterFirstWithHostNet`，P 使用 `ClusterFirst`。
5. 可在选定 overlay 添加 JSON patch 调整 namespace、tolerations、镜像或资源配额；修改 CR 内嵌数组使用 JSON patch，避免 strategic merge 覆盖整组 resources/cases。若改目标 namespace，须同步目标输出 `pDNS` / `hDNS`。若改管理 namespace，须同步 CR、参数 ConfigMap 和 Secret 的 namespace；普通 Kustomize namespace 变换不会替你调整 CR 内的远端 namespace。

目标 namespace `net-matrix-target` 和五个来源 namespace `net-matrix-src-*` 均使用 `Create + dedicated`，必须尚不存在。每个来源 namespace 由对应 HTTPSource 独占；即使使用同一个被测集群，也不可共用一个 Create namespace。测试 CR 的整个目标 spec、来源 environment 不可变；改这些字段必须完成清理后重建，不能期望 apply 自动替换远端资源。

目标单副本使用裸 Pod，便于直接导出 PodIP 与身份，并避免副本选择的不确定性；不模拟 Deployment 更新、反亲和或故障恢复。H 和 P 后端都固定 A；可将 A 选择为独立 monitor、B 选择为入口节点，以覆盖 C1 VIP→H 跨节点故障路径，须现场确认 VIP 当前在 B。

## 离线检查

```bash
kubectl kustomize example/net-matrix/overlays/cluster > /tmp/net-matrix-cluster.yaml
# local / vip / fip 同理；只渲染，不连接 API server。
go test ./example/net-matrix -v
go build ./...
go test ./...
```

需要本机 `kubectl`（含 Kustomize）；校验不会读取集群资源。仓库 `make lint` 还依赖自定义 logcheck 插件及与 Go 工具链兼容的 golangci-lint，未安装插件时无法完成该检查。

离线校验使用合成的地址和 HTTP 响应，不执行实际网络请求。渲染结果须检查：节点替换正确、P/H DNS policy 正确、没有占位地址、每个来源的 kubeconfig Secret 正确、没有凭据进入配置。

## 现场执行步骤（本次未执行）

明确三个集群的 kubeconfig/context，先安装并确认 operator 就绪。执行器镜像由 operator 的 `--executor-image` 配置，须能被被测和外部执行集群拉取；不要向 Job 挂载连接 Secret。

```bash
# 仅在已确认的管理集群执行；路径替换为本地实际 kubeconfig。
export KUBECONFIG=/path/to/management.kubeconfig
kubectl config current-context
kubectl create namespace network-tests
kubectl -n network-tests create secret generic target-kubeconfig \
  --from-file=kubeconfig=/path/to/target.kubeconfig
kubectl -n network-tests create secret generic external-kubeconfig \
  --from-file=kubeconfig=/path/to/external.kubeconfig

# 选一个场景，配置完成后执行。
kubectl apply -k example/net-matrix/overlays/cluster
kubectl -n network-tests wait --for=condition=Ready testtarget/net-matrix --timeout=10m
kubectl -n network-tests get testtarget net-matrix -o yaml
kubectl -n network-tests get httpsource
kubectl -n network-tests get httpsource net-matrix-external -o yaml
```

每个 HTTPSource 最多等待准备 10 分钟、执行 10 分钟（含调度/拉镜像）；每条路径重复 3 次、间隔 1 秒、单次请求超时 5 秒。次数用于基本稳定性检查，不构成性能基线或负载测试。测试用例顺序执行，前一条失败不会跳过其他条目。

检查五个 HTTPSource 的 `status.history` 最新轮次及 Conditions，并核对对应远端 Job/Pod 终态、日志、TestTarget 输出和 Ready Endpoint。不能仅看 Job 完成或 manager 正常。正向断言要求 HTTP 200、匹配的 P/H Pod 身份与网络模式、A 节点身份、非空接收源地址、正确回显的请求标识；源地址用于取证，不预设 SNAT 地址。请求标识标记子用例，同一子用例的三次请求使用同一标识，跨轮次及重复请求须结合 history run id、执行序号、时间窗口、真实四元组和必要的 TCP seq 关联。

默认路径预期可达。若现场不支持直连、无 NodePort loopback 前端、缺少路由或未授权，应先把对应项目从运行 cases 移除，在结果记录中标为 SKIP/不适用并写原因；不得让模板的默认 allow 替代产品契约。N11-localhost 是有条件的 Socket LB 对照，其失败不能自动判为外部入口故障。N11-nodeip 保留本机 NodeIP 对照。

Local 场景 external N07 使用 `error != null`，通过表示预期拒绝，不等同于普通网络 PASS。必须同时确认后端 Ready、B 无本地 Ready Endpoint、同来源 N08 成功，以及 Cluster 场景 N07 成功；单独的超时可能由路由/安全组等原因造成，不能直接归因于 Local 策略。完整故障边界仍需按[覆盖索引](coverage.md)采证。

保存最新结果后可修改 `spec.runToken` 请求重新运行，例如：

```bash
kubectl -n network-tests patch httpsource net-matrix-external --type=merge \
  -p '{"spec":{"runToken":"manual-run-2"}}'
```

当前实现仅在没有在飞轮次且摘要变化时派发新 Job，未实现完整快照/排队语义。等待上一轮结束后再修改。运行日志默认保留 24 小时，历史保留 3 轮，采证应及时且脱敏；status 只保留汇总，矩阵所需的真实四元组/接收源信息应通过受控采证补充，不能假设 status 包含全响应。

## 记录与清理

复制[结果模板](result-template.yaml)，为每个环境、来源、路径和 P/H 后端填写独立记录；网络、认证、业务分别统计。纯 HTTP 探针只能判网络与探针身份，401、无效身份拒绝都不能证明真实认证/业务通过。未执行项保持 SKIP，认证凭据缺失写明原因。

先删除五个 HTTPSource，等待来源 finalizer 完成，确认它们创建的 Job、配置和专属 namespace 已清理；再删除 TestTarget，等待远端探针、Service、ConfigMap 和目标 namespace 清理。不要直接删除 CRD、ledger、finalizer 或整个管理 namespace。

```bash
kubectl -n network-tests delete httpsource \
  net-matrix-p-a net-matrix-p-b net-matrix-h-a net-matrix-h-b net-matrix-external \
  --timeout=10m
kubectl -n network-tests delete testtarget net-matrix --timeout=10m
kubectl -n network-tests delete configmap net-matrix-settings
```

通过被测/外部集群 kubeconfig 检查上述专属 namespace 确已消失，再将结果中的 cleanup 标为 verified。UID 不符或 ledger 缺失导致清理失败时，记录证据并调查，不强制移除所有权保护。连接 Secret/管理 namespace 只有在确认本次新建且无人共用时才单独删除。不同 overlay 切换前必须完成上述清理，避免不可变 spec 和 namespace 所有权冲突。默认流程不修改 SG、路由，不漂移 VIP，不重启网络 agent；故障注入和配置变更需要独立授权的测试步骤。
