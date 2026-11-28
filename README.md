# modelserve-operator

[![Lint](https://github.com/zhexizx/modelserve-operator/actions/workflows/lint.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/lint.yml)
[![Tests](https://github.com/zhexizx/modelserve-operator/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/test.yml)
[![E2E Tests](https://github.com/zhexizx/modelserve-operator/actions/workflows/test-e2e.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/test-e2e.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

基于 Kubebuilder 编写的 Kubernetes Operator，用于声明式部署模型推理服务，并支持按副本比例的金丝雀发布（精简版 KServe），可在单机 kind 上一键运行。默认使用内置的关键词审核服务 [`cmd/model-server`](cmd/model-server/main.go) 做演示，不涉及 GPU 调度或真实推理框架（见[局限与 Roadmap](#局限与-roadmap)）。

## 架构与示例

```text
kubectl apply ModelDeployment (serving.zhexi.dev/v1alpha1, shortName: md)
            │
            ▼
   ModelServe Operator (Reconcile + Owns + OwnerReference)
      ├── Deployment  <name>-stable   ← replicas × (100 - weight)%
      │     └── initContainer(busybox wget modelURI → emptyDir) + server
      ├── Deployment  <name>-canary   ← replicas × weight%  (canary=nil 时主动删除)
      │     └── initContainer(busybox wget canary.modelURI → emptyDir) + server
      └── Service     <name> (80 → http)
            └── selector 仅匹配 app.kubernetes.io/instance=<name>，同时选中两组 Pod
```

[`config/samples/serving_v1alpha1_modeldeployment.yaml`](config/samples/serving_v1alpha1_modeldeployment.yaml)：

```yaml
apiVersion: serving.zhexi.dev/v1alpha1
kind: ModelDeployment
metadata:
  name: review-moderator
spec:
  image: model-server:v1
  modelURI: https://raw.githubusercontent.com/zhexizx/modelserve-operator/main/models/keywords-v1.txt
  replicas: 5
  canary:
    image: model-server:v1
    modelURI: https://raw.githubusercontent.com/zhexizx/modelserve-operator/main/models/keywords-v2.txt
    weight: 20
```

```text
$ kubectl get md -n demo
NAME               READY   WEIGHT   STABLE   CANARY   AGE
review-moderator   True    20       4        1        27s
```

`keywords-v1.txt` 不含“返现”（返回 `approve`/`v1`），`keywords-v2.txt` 新增了“返现”（返回 `reject`/`v2`），发送同一条 `"好评返现"` 即可验证 80/20 分流。

## 运行

依赖：Docker、kind、kubectl、Go 1.26。

```bash
make kind-demo          # 新建独立集群 modelserve-demo，部署 operator 并发送 100 次请求验证分流
make kind-demo-clean    # 删除演示集群
```

演示集群启动后，可直接体验灰度扩量、回滚与级联删除：

```bash
kubectl patch md review-moderator -n demo --type=merge -p '{"spec":{"canary":{"weight":60}}}'
kubectl patch md review-moderator -n demo --type=merge -p '{"spec":{"canary":null}}'
kubectl delete md review-moderator -n demo
```

开发与测试：

```bash
make test               # manifests/deepcopy + fmt + vet + 单测与 envtest（无需 kind）
make lint               # golangci-lint（含 Kubernetes logcheck 插件）
make test-e2e           # 独立 kind 集群运行 7 个 e2e 用例，通过后自动清理
make run                # 本地启动 controller，连接当前 kubeconfig
```

> 若宿主机终端配置了 `127.0.0.1` 回环代理，跑 `make test-e2e` 前请清空代理环境变量（`make kind-demo` 已自动处理，原因见 [`docs/troubleshooting.md`](docs/troubleshooting.md) 第 8 条）。

## 验证与 CI

| 项目 | 实测结果 | 位置 |
|---|---|---|
| 纯函数单测 + envtest | 25 个 envtest 用例（含 10 组非法 schema 与 6 组边界值），controller 覆盖率 **89.8%**；`go test -overlay` 注入 9 种常见 bug 全部抓出 | `internal/controller/*_test.go` |
| kind e2e（7 用例） | 覆盖 controller/metrics、4/1 创建与 5 个 Ready 端点、100 次 `"好评返现"` 分流（`fail=0`）、weight 20→60、删除 canary、删除 MD 级联清理 | `test/e2e/e2e_test.go` |
| RBAC 反向验证 | 临时移除 `services` 的 `+kubebuilder:rbac` marker 后，e2e 在用例 1 失败，日志准确捕获 `services is forbidden` | `modeldeployment_controller.go` |
| Conflict 稳定性 | `weight 20 ↔ 60` 连续切换 4 轮触发 12 次乐观锁 Conflict，0 次 status 闪 `0/0` 或 `Degraded=True` | `readiness.go`、`readiness_test.go` |

GitHub Actions 每次 push/PR 自动运行 `lint.yml`、`test.yml` 和 `test-e2e.yml`（固定 `kind v0.33.0`）。

## 设计取舍

- **零依赖分流与副本边界**：不引入 Istio / Gateway API，靠共享 Service + 副本比例分流，Deployment selector 额外带 `serving.zhexi.dev/track` 防止互抢 Pod；`total >= 2` 且 `0 < weight < 100` 时把 canary 夹紧在 `[1, total-1]`，避免小权重算成 0。
- **复用原生类型**：`spec.env` 和 `spec.resources` 直接复用 `[]corev1.EnvVar` 与 `corev1.ResourceRequirements`，天然支持 `secretKeyRef` 等能力；`status` 只记录观测事实，不重复存放 `weight`。
- **可信的 Status 状态机**：`observedGeneration == generation` 才说明 status 对应当前 spec；`Ready` 与 `Progressing` 互斥，`Degraded` 独立；`deploymentReady` 参考 `kubectl rollout status` 同时校验 `ObservedGeneration`、`UpdatedReplicas`、`AvailableReplicas` 和 `Replicas`。
- **Conflict 与错误处理**：`409 Conflict` 直接返回框架退避重试而不写 status；其他错误写 `Degraded=True` 并更新 `observedGeneration`，但保留上次 ready 副本数，并用 `errors.Join` 避免吞掉原始错误。
- **canary 生命周期**：`spec.canary == nil` 时主动删除 `<name>-canary` 并将 `canaryDone` 置为 `true`；`weight == 0` 时保留 0 副本 Deployment。

## 局限与 Roadmap

- **分流精度**：受总副本数粒度与 Service 连接级负载均衡限制；精细切流需接入 Gateway API / Istio。
- **Server-Side Apply**：当前 `CreateOrUpdate` 覆写整个 `PodTemplateSpec`，会清空 API server 默认值导致每次 reconcile 都产生 Update（不触发滚动但增加 Conflict），计划改为 SSA。
- **可配置性与异常透出**：initContainer 镜像固定为 `busybox:1.36` 且默认从 GitHub raw 拉取词表；`Degraded` 暂未汇总底层 Deployment 的 `ProgressDeadlineExceeded`。
- **后续功能**：Validating Webhook、自动扩缩容（含缩容到 0）、GPU 调度、基于指标自动推进/回滚、`model-server` 接入 OpenAI 兼容 LLM 后端。

## 文档

- [`docs/troubleshooting.md`](docs/troubleshooting.md)：10 个开发与测试踩坑记录（根因与预防）。
- [`hack/`](hack/)：前期手工部署 Pod / 金丝雀 / CRD 的演进过程。
