# nettest-operator

在任意集群里创建被测网络资源，并从另一个集群发真实 HTTP/HTTPS 流量验证连通性与网关行为。

设计依据：[`../docs/2026-11-19-network-test-operator-design.md`](../docs/2026-11-19-network-test-operator-design.md)。

## 两个 CR

| Kind | 作用 |
|---|---|
| `TestTarget` | 被测侧：按 kubeconfig 在目标集群创建资源（Deployment/Service/自定义 CR 均可），等待就绪，导出可用的地址（`status.outputs`）。 |
| `HTTPSource` | 执行侧：按 kubeconfig 在执行集群起一个 Job，按用例发 HTTP 请求并断言，把每轮结果写进 `status.history`。 |

两者都是 namespace 级、group `nettest.io/v1alpha1`。`HTTPSource` 通过 `spec.test.targetRef` 引用同 namespace 的 `TestTarget`，并把它的 `status.outputs` 作为绑定变量。

## 两个二进制

| 入口 | 产物 | 镜像 |
|---|---|---|
| `cmd/operator` | `bin/manager` | `Dockerfile` |
| `cmd/http-executor` | `bin/http-executor` | `Dockerfile.http-executor` |

执行器**不 import `api/`**，只依赖 `internal/protocol`、`internal/limits`、`internal/cel`、`internal/httpexec`。这样镜像小（约 17 MB），且执行器代码里根本没有读取 kubeconfig 的路径：被测网络里的一个恶意响应无法把 operator 的凭据带出去。

Job 里的容器名固定为 `executor`（`ExecutorContainerName`），与二进制/镜像名 `http-executor` 是两个概念。配置文件名固定 `/etc/nettest/run.json`。

## 快速上手

```bash
# 1. 两个集群的 kubeconfig 放进 Secret（key 默认 kubeconfig）
kubectl -n network-tests create secret generic target-kubeconfig --from-file=kubeconfig=./target.kubeconfig
kubectl -n network-tests create secret generic source-kubeconfig --from-file=kubeconfig=./source.kubeconfig

# 2. 安装 CRD 与 operator
make install
make docker-build docker-push IMG=<registry>/nettest-operator:tag
make docker-build-http-executor docker-push-http-executor IMG_HTTP_EXECUTOR=<registry>/nettest-http-executor:tag
make deploy IMG=<registry>/nettest-operator:tag IMG_HTTP_EXECUTOR=<registry>/nettest-http-executor:tag

# 3. 示例
kubectl apply -f config/samples/target-nodeport.yaml
kubectl -n network-tests get testtarget dynamic-nodeport -o jsonpath='{.status.outputs}'
kubectl apply -f config/samples/source-static.yaml
kubectl -n network-tests get httpsource static-vip-probe
```

`--executor-image` 必须指向**被测集群能拉到的**仓库，否则 Job 会 ImagePullBackOff。

## 语义要点

- **不可变**：`spec.environment`（source）与整个 `spec`（target）由 reconcile 时的摘要比对保护，改动报 `EnvironmentImmutable`。没有 admission webhook，因此字段在 CRD 层面仍可写，但不会被接受执行。
- **不修复漂移**：目标资源被删掉就报 `Missing`，被改就报 `Modified`，operator 既不会重建也不会还原。只有它自己创建的对象才在删除时清理。
- **所有权靠 ledger**：每个 target 在管理集群有一个 `nettest-ledger-<uid>` ConfigMap，记录它创建的对象及 UID。ledger 丢失时拒绝重建，而不是盲建。创建模式下的 namespace 靠 `nettest.io/managed-by` 标记加记录的 UID 双重判定；两者不符就拒绝接管。
- **失败不等于错误**：被测目标不可达时 `error != null`、`response` 无字段，此时断言判为 **Failed** 而不是 Error，因为"目标不可达"正是被测项。表达式本身写错才是 Error。
- **结果只从终态日志读一次**：Pod 进入终态后才读 `executor` 容器的日志；Pod 已被 GC 时报 `ResultsUnavailable`，绝不伪造空结果。日志里的 run id、source UID、摘要、序号都会校验，截断或串号一律拒绝。
- **`connectTo` 是整个请求生命周期的固定拨号目标**，包括所有重定向跳转；跨域跳转丢弃全部自定义 header。
- **限额**：见 `internal/limits/limits.go`，超限一律报错，不静默截断。

## 开发

```bash
make manifests generate   # 改 *_types.go 或 marker 后必跑
make build                # bin/manager + bin/http-executor
make test                 # 单元测试
```

测试用 fake client 加 `httptest`，**没有 envtest**（kubebuilder 的测试资产在此网络不可达），因此完整 reconcile 循环没有自动化覆盖，靠集群验收补足。

## 已知边界

- 设计文档第 4 步（source 侧快照/排队语义）尚未实现，当前只有 `TODO(step4)` 护栏：无在飞轮次且配置摘要变化时才派发新 Job。
- 跨集群链路只在单集群上验证过（被测集群与执行集群为同一个），真正的跨集群未验证。

## License

Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
