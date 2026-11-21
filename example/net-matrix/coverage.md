# 网络矩阵覆盖索引

依据工作区 [EKS 网络测试矩阵](../../../docs/2026-11-13-eks-network-test-matrix.md)，本目录提供“基础路径可执行 + 全矩阵覆盖索引”。执行入口、配置替换及 Kustomize 用法见 [README](README.md)，单条结果复制 [记录模板](result-template.yaml)。索引不是测试报告：**当前所有条目均未验证，默认结果 SKIP**；只有本次运行的有效证据才能改变结果。

## 覆盖标记与固定拓扑

- **自动**：提供可执行 HTTPSource 用例模板；仍需配置、部署和人工审核证据，不能据此宣称 PASS。
- **部分**：模板覆盖基础网络子集；完整矩阵项还需要下述人工验证。
- **人工**：仅提供索引、前置条件与操作步骤，无自动化脚本。
- **未验证**：执行状态，与上述实现方式独立。SKIP 必须填写原因，不计为覆盖完成。

被测集群选定两个不同节点 A/B；P（普通 Pod）与 H（hostNetwork）后端各一个副本，固定 A。P/H 客户端分别固定 A/B。A 是有本地后端入口，B 是无本地后端入口。H 使用不冲突的高端口及 `ClusterFirstWithHostNet`，P 使用 `ClusterFirst`；Raptor 注解必须按真实网络配置。探针仅用 Python stdlib，响应包含 `pod`、`node`、`source_ip`、`request_id`、`host_network`。应断言全部身份字段并关联请求 ID，不能只断言 HTTP 200。

external 来源是**独立执行集群的 H Job**，不是被测集群 B 上的 Job。必须记录执行集群/节点/物理宿主及实际出口；该来源模拟矩阵中的外部 busybox，不自动等价于某个生产外部网络。若执行集群与被测集群没有被批准的访问路径，保留 SKIP。Cluster 为默认策略；入口为 [Cluster overlay](overlays/cluster/kustomization.yaml)，引用 [基础清单](base/kustomization.yaml)。[Local overlay](overlays/local/kustomization.yaml) 独立修改两个 Service 的策略与 N07 拒绝预期；[VIP overlay](overlays/vip/kustomization.yaml) 基于 Cluster 追加 N09/N12；[FIP overlay](overlays/fip/kustomization.yaml) 基于 VIP 追加 N10。逐个运行并留存独立记录，避免混合策略或入口。节点与 NodeIP 在 [settings](base/settings.yaml) 替换，VIP/FIP 在 [target](base/target.yaml) 的 outputs CEL 字符串中修改；VIP/FIP 需现场发现，不创建或漂移 VIP/FIP。资源定义见 [target](base/target.yaml) 与 [sources](base/sources.yaml)；固定 TestTarget 为 `net-matrix`，五个 HTTPSource 为 `net-matrix-{p-a,p-b,h-a,h-b,external}`。

每条路径分别记录 P/H 后端、来源 A/B/external、入口 A/B/VIP/FIP、实际策略及 C 环境编号。H 后端直连目标是 A 的 NodeIP:监听端口；不能当作具有独立地址的普通 Pod。N11 的 localhost 与 NodeIP 必须分成两条结果。发现地址不等于验证可达。

## C1–C5 环境索引

| 编号 | 必需配置及前置条件 | 覆盖方式 | 状态 |
|---|---|---|---|
| C1 | Raptor/内置 Cilium eBPF，控制面 FIP 关闭；优先选择独立 monitor，验证 VIP→H | 部分：基础路径模板；真实环境人工准备 | 未验证 |
| C2 | Raptor/内置 Cilium eBPF，控制面 FIP 开启；确认 SG 专属补绑不执行 | 部分：基础路径模板；SG 分支人工 | 未验证 |
| C3 | 原生 Cilium/eBPF，FIP 关闭；产品明确支持才运行 | 部分：基础路径模板；环境人工 | 未验证 |
| C4 | 原生 Cilium/eBPF，FIP 开启；产品明确支持才运行 | 部分：基础路径模板；环境人工 | 未验证 |
| C5 | 产品支持的 kube-proxy 模式及 FIP 开/关；不构造不支持组合 | 部分：基础路径模板；环境人工 | 未验证 |

独立记录 Pod 出口（隔离/外部出口/白名单）、CNI 与内置 Cilium 版本、SNAT/DSR 等实际转发模式、组件融合/分离、节点与物理宿主、单/多副本、新建/升级。关闭控制面 FIP 不能推导 Pod 出口能力。不同 VM 同物理宿主的成功不能替代跨物理宿主验证。

## N01–N12 基础路径

以下均有请求模板；“自动”只说明基础 HTTP 路径可运行。P/H 两类后端都要生成独立结果；预期 allow/deny/not-applicable 必须在运行前依据授权和可路由性确认。

| 编号 | 模板来源与目标 | 覆盖方式与断言边界 | 状态 |
|---|---|---|---|
| N01 | P-A → A 上 P/H endpoint | 自动：同节点直连、后端身份与请求 ID | 未验证 |
| N02 | P-B → A 上 P/H endpoint | 自动：跨节点直连；物理宿主路径另取证 | 未验证 |
| N03 | H-A、H-B → A 上 P/H endpoint | 自动：主机→Pod/主机路径，同/跨节点分开 | 未验证 |
| N04 | P-A、P-B → P/H ClusterIP | 自动：Service 转发与后端身份 | 未验证 |
| N05 | P-A、P-B → P/H Service DNS | 自动：解析后 HTTP；不替代 UDP/TCP53 全覆盖 | 未验证 |
| N06 | H-A、H-B → P/H ClusterIP、Service DNS | 自动：IP/DNS 分开记录；主机 Service/DNS | 未验证 |
| N07 | external H → B NodeIP:NodePort | 自动：无本地后端入口；默认 Cluster 跨节点回程 | 未验证 |
| N08 | 同一 external H → A NodeIP:NodePort | 自动：有本地后端入口；与 N07 同来源对照 | 未验证 |
| N09 | 同一 external H → VIP:NodePort | 部分：VIP overlay；前端、持有节点、SNAT/SG 人工取证 | 未验证 |
| N10 | external H → FIP:NodePort | 部分：FIP overlay；真实 FIP→VIP 映射及回程人工确认 | 未验证 |
| N11 | H-A → localhost:NodePort、A NodeIP:NodePort | 自动：两种地址独立结果；Socket LB 对照，不替代外部入站 | 未验证 |
| N12 | H-A → VIP:NodePort | 部分：VIP overlay；本机 VIP 对照，持有关系人工记录 | 未验证 |

NodePort 对照应从**同一个 external 来源**测试 A/B/VIP，记录 VIP 持有节点；若持有节点不是 A/B，不能假设已有持有/非持有全覆盖。Local 模式 A 有本地 Ready 后端才预期允许；B 无本地后端不要求跨节点转发，按产品契约预期拒绝/不可用，不将其算作 Cluster 故障。localhost 的支持性依实际转发配置预先确定，禁止为了通过而改动生产 CNI。

## S01–S06 策略索引

| 编号 | 覆盖方式 | 前置条件与补充验证 | 状态 |
|---|---|---|---|
| S01 Cluster | 自动：默认基础路径 | P/H、A/B 入站与同源对照；实际 NAT 仍需证据 | 未验证 |
| S02 Local | 部分：独立 Local overlay | A 有、B 无本地 Ready 后端；按契约分别允许/拒绝，源保留人工抓包 | 未验证 |
| S03 P 默认拒绝→精确放行 | 人工 M1 | CNI 支持 NetworkPolicy；仅批准测试 namespace，正负来源分开 | 未验证 |
| S04 H remote-group/VIP 身份 | 人工 M2 | 真实 SG、AAP、端口与 VIP 成员关系；允许与未授权来源 | 未验证 |
| S05 P/H DNS policy | 部分：基础 DNS 请求 | P ClusterFirst、H ClusterFirstWithHostNet；外部域名与 UDP/TCP53 用 M3 补齐 | 未验证 |
| S06 无效/有效短期身份 | 人工 M4 | 受控服务和短期身份；网络、认证、业务分别记录 | 未验证 |

## E01–E07 出站索引

所有 E 项分别使用 P/H 来源；受控依赖的目标、协议与预期先确认。本示例不创建外部依赖、不提供认证材料。

| 编号 | 目标与前置条件 | 覆盖方式/步骤 | 状态 |
|---|---|---|---|
| E01 | CoreDNS，受控内部/外部域名及 DNS 服务地址 | 部分：基础 Service DNS；M3 补 UDP/TCP53、外部域名 | 未验证 |
| E02 | Kubernetes API ClusterIP，可信 CA 与受控身份 | 人工 M3/M4：TCP、TLS、认证、授权 API | 未验证 |
| E03 | API NodeIP/VIP，允许的访问路径 | 人工 M3/M4：与 E02 同源对照，核对证书 SAN | 未验证 |
| E04 | Keystone，受控端点和有效短期身份获取流程 | 人工 M3/M4：DNS/TCP/TLS/认证 | 未验证 |
| E05 | 实际 OpenStack API，服务发现及受控租户权限 | 人工 M4：Neutron/Nova/Cinder 实际调用 | 未验证 |
| E06 | 集群内真实业务依赖与协议契约 | 人工 M3/M4：HTTP/数据库/消息队列实际操作 | 未验证 |
| E07 | 受控外部服务与已知回程 | 人工 M3：路由、实际 SNAT 与返回路径 | 未验证 |

隔离 Pod 网络可预期拒绝 E04/E05/E07，但需要这些依赖的组件若部署在该网络，应另记业务/部署方案 FAIL，不能用“预期隔离”代替功能验收。

## A01–A09 真实组件索引

| 编号 | 覆盖方式 | 前置条件、通过标准及步骤 | 状态 |
|---|---|---|---|
| A01 HTTP 探针 P/H | 自动：基础路径 | HTTP 正确、身份/请求 ID/网络模式正确；不是仅 TCP 成功 | 未验证 |
| A02 emla-apiserver | 人工 M4 | 支持的 P/H 模式；入口、有效短期认证、真实 API 数据均正确 | 未验证 |
| A03 k8s-keystone-auth | 人工 M4 | 各 API Server 实际调用 webhook/Keystone；有效通过、无效明确拒绝 | 未验证 |
| A04 仅依赖 K8s 的 operator | 人工 M5 | List/Watch、测试 CR reconcile、回收；本示例的资源创建不代表真实 operator 功能通过 | 未验证 |
| A05 依赖外部 API 的 operator | 人工 M4/M5 | 认证、下游调用和实际 reconcile 均成功 | 未验证 |
| A06 admission webhook | 人工 M5 | API Server 真实请求；合法允许、非法拒绝，TLS/CA 正确 | 未验证 |
| A07 普通业务 P | 人工 M5 | Service/DNS/依赖/隔离均满足业务契约 | 未验证 |
| A08 主机网络业务 H | 部分：探针只覆盖监听/基础 Service | M2/M5 补真实 SG、端口冲突、反亲和和业务 | 未验证 |
| A09 多副本及更新 | 人工 M6 | 单后端基线后单独授权扩容/更新；Endpoint 与连续性符合策略 | 未验证 |

HTTP 401 只能证明 HTTP 入口作出响应；无效 TokenReview 明确拒绝也不能替代有效身份成功。缺少短期凭据时认证/业务维持 SKIP，网络可单独根据证据判定。

## V01–V11 VIP 安全组专项

本示例不修改 SG/AAP/VIP，不实现 CAPO 分支测试；可执行探针只辅助 V08/V09 数据路径取证。

| 编号 | 场景及前置条件 | 覆盖方式/步骤 | 状态 |
|---|---|---|---|
| V01 | 无 FIP 新建，托管 SG 与 VIP 同轮就绪 | 人工 M2/M6：补绑 controlPlane/worker SG | 未验证 |
| V02 | 无 FIP 存量 VIP，已有额外组 | 人工 M2/M6：补缺失组且保留原组 | 未验证 |
| V03 | 可观测的重复 reconcile | 人工 M2：不重复追加，无无意义 UpdatePort | 未验证 |
| V04 | FIP 开启或字段未设 | 人工 M2：专属补绑逻辑不执行 | 未验证 |
| V05 | 非托管 SG / 无 VIP | 人工 M2：不操作 VIP 端口 | 未验证 |
| V06 | GetPort/UpdatePort 故障 | 人工 M6：独立授权注入，错误可观测、重试且不误报 | 未验证 |
| V07 | 可读 OVN 地址集合/ACL 的测试环境 | 人工 M2：确认实际数据面 VIP 成员身份 | 未验证 |
| V08 | VIP NodePort→H 后端 | 部分：N09-H；M2 补真实后端端口 SG 匹配 | 未验证 |
| V09 | VIP NodePort→P 后端 | 部分：N09-P；M2 比较基线不回退 | 未验证 |
| V10 | 受控未授权来源可到达测试网络 | 人工 M1/M2：直连后端仍隔离，覆盖两组既有 remote-group 规则 | 未验证 |
| V11 | 产品支持 FIP 状态切换并单独授权 | 人工 M6：记录历史绑定保留/清理契约；当前实现不会自动移除历史追加绑定 | 未验证 |

## 生命周期索引

下列 L 编号仅为本目录索引，对应原矩阵第 8 节，不新增产品承诺。

| 编号 | 场景与前置条件 | 覆盖方式/步骤 | 状态 |
|---|---|---|---|
| L01 | 单副本固定 A 的基线 | 部分：基础模板；结果确认后才进入多副本 | 未验证 |
| L02 | 新建/存量升级/组件重建 | 人工 M6：比较 endpoint、SG、VIP 一致性 | 未验证 |
| L03 | VIP 持有节点变化 | 人工 M6：授权切换后复测 N07–N12、SNAT/SG | 未验证 |
| L04 | 跨 VM 同宿主、跨物理宿主 | 人工 M3/M6：发现宿主拓扑，同源对照与隧道证据 | 未验证 |
| L05 | H 重建、反亲和及 Recreate | 人工 M6：端口独占、更新策略、批准的中断窗口 | 未验证 |
| L06 | 故障注入/SG/路由/agent/VIP 操作 | 人工 M6：独立授权、保存原配置、回滚验证 | 未验证 |

## 集中人工验证步骤

所有步骤先按 [记录模板](result-template.yaml) 填写预期、资源、授权、超时和停止条件，再操作；缺条件记 SKIP。下述步骤不附加脚本，不自动修改基础设施。

1. **M0 基线与实际来源**：确认三个集群 context、namespace、A/B、资源 UID、P/H Ready endpoint 与真实端口；发现 VIP 持有节点/FIP 映射及物理宿主。在同一 external H 来源依次发 A/B/VIP 请求，用唯一 request_id 关联探针响应和必要的同窗口抓包。记录 Job 出口 IP、入口前/后 NAT 四元组、后端收到的 source_ip；探针单一字段不能独自证明中间 NAT。上游 SNAT 后，客户端固定源端口不能当作 VM 内四元组，必要时关联 TCP seq。
2. **M1 NetworkPolicy 正负向**：获授权后保存测试 namespace 策略，限定本次 P 后端标签，施加默认拒绝；从允许/未允许的受控 P/H/external 来源分别测试，再仅精确放行预先批准来源、协议和端口并复测。H 的行为按 CNI/Host Firewall 能力定义，不直接照搬 P；返回超时需结合策略命中证据，不能单凭超时记 EXPECTED_DENY。恢复原策略并复测基线。
3. **M2 SG/VIP**：先只读采集 VIP 预留端口、绑定 SG、AAP、两组规则与 remote-group 地址集合、入口/后端实际端口及 OVN ACL；将本次请求对应的 NAT 源与允许身份匹配。V01–V06 需产品测试环境、reconcile/API 调用证据；V07 需数据面证据。经单独授权的 SG 改动只针对测试对象，保留已有组；验证授权来源通过、非授权来源拒绝，结束恢复并验证。禁止全局放宽 SG。
4. **M3 DNS/出口分层**：从同一 P/H 来源对受控 DNS 做内部/外部域名 UDP 与 TCP53 对照，再比较地址直连与域名请求。对 E02–E07 分开检查 DNS、TCP、TLS、HTTP/真实协议，记录出口设备、路由查询和实际 SNAT/回程；节点与 Pod 出口分别测。按需只读查看 LB/RevNAT、CT/NAT、入口/后端抓包、OVN trace 和策略路由；不删除路由表、不重启 agent。
5. **M4 认证/业务**：通过环境既定安全流程取得受控短期身份，禁止写入示例或记录。先无效身份验证明确拒绝，再用有效身份验证授权的真实 API/业务响应；各 API Server 的 webhook 调用均要有脱敏证据。网络、认证、业务分别记结果；缺身份即 SKIP，401 不记认证 PASS，POST 超时不直接定为 TCP 故障。
6. **M5 真实组件**：记录组件版本/模式/依赖；以最小测试 CR 验证 List/Watch、reconcile 和清理；webhook 通过 API Server 提交合法/非法对象，验证响应和 CA/TLS。普通/主机网络业务按真实协议与隔离契约验证，H 补端口冲突和反亲和证据。只使用批准的测试资源，不操作生产对象。
7. **M6 生命周期/故障**：取得针对创建/升级/扩容/重建/VIP 切换/错误注入的独立授权，预先保存配置、定义中断窗口与回滚触发条件。先 L01，再单变量触发；持续记录请求 ID、endpoint 变化、错误与恢复时刻，确认终止后端不再接新连接、策略窗口内恢复。跨物理宿主重新跑基线。故障注入结束立即恢复并只读核对 SG/VIP/路由/副本与健康，未恢复不得报告 cleanup verified。

## 超时、证据、结果与清理

当前基础清单单请求超时 5 秒，每用例重复 3 次、间隔 1 秒；TestTarget provisionTimeout、HTTPSource prepareTimeout/executionTimeout 均为 10 分钟。分别记录准备与执行时间预算；清理建议限时 10 分钟，超时需记录残留并继续按所有权排查。修改后以实际渲染清单为准并写入结果。执行器单请求硬上限 60 秒、单轮硬上限 1 小时；生命周期与故障实验另设经确认的窗口，禁止无限等待。定位可先减少到一次请求，再按环境基线确定重复/并发/延迟阈值，不将重试掩盖的成功作为连续性通过。模板请求 ID 以用例名标识，跨运行和重复请求需额外结合 run id、时间窗口、真实四元组及 TCP seq；需逐请求唯一标识时先定制请求 ID，不能仅凭同名 ID 认定同一连接。

结果按单环境、单来源、单入口、单后端、单策略记录，保留 HTTPSource history、run id/Job UID、TestTarget 输出、Pod/EndpointSlice、探针脱敏响应和相关时间戳。失败先按 M0→DNS/直连→同源入口对照→LB/CT/NAT→抓包→SG/OVN→路由→下游功能逐层取证，不默认采全量日志。限时采集退出 124 仅在确认已启动并采到有效对照时可接受；请求超时仍按其实际预期判定，不能凭“无 drop 日志”定位故障。

网络 PASS、认证 PASS、业务 PASS 分别汇总；PASS/FAIL/EXPECTED_DENY/SKIP 是结果，未验证是执行状态。EXPECTED_DENY 需要预先定义的拒绝预期及策略证据；意外断网不是策略通过。unsupported/not-applicable 写入 SKIP 原因，不计覆盖完成。

清理前保存脱敏证据和本次创建的对象名/UID。先删除本次 HTTPSource 并等待执行 Job/远端资源回收，再删除 TestTarget，等待 finalizer 与 ledger 完成；核对管理/执行/被测集群的对象 UID、namespace 所有权及残留。手工变更恢复到保存配置，验证 SG/VIP/路由/副本和基线路径。Secret 仅在确认本次创建且无人共享后删除；禁止删除 CRD、强移 finalizer、删除他人 namespace 或通过广泛标签清空资源。失败或 UID 不符时保留资源并记录残留及责任人，不伪造清理成功。

## 授权边界与最小验收集合

默认仅部署和回收本次批准的探针/测试 CR，并对明确目标发受控请求；hostNetwork 可占用节点端口，执行前须确认端口和 namespace 权限。独立执行集群 H Job 不提供任意外部扫描授权。NetworkPolicy、SG/AAP、VIP 漂移、FIP 切换、路由修改、agent 重启、节点故障、真实业务写操作均须已有明确的独立授权和回滚方案，未授权保持 SKIP。禁止提交 kubeconfig、Token、密码、私钥、证书私钥、Secret 内容、认证请求/响应体；证据只保留脱敏摘要及访问受控的引用，不填凭据。

发布验收至少补齐：C1+VIP+H+分离 monitor；C1+VIP+P 的同/跨节点；C1 P/H→Keystone 的网络与有效认证；C2 SG 专属补绑不执行；每种支持网络至少一次跨物理宿主和 API Server→webhook 真实调用。基础模板成功只完成其中一部分，不能把整张矩阵或完整生命周期标为通过。
