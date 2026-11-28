# 排障与踩坑记录

整理自开发与测试过程中的真实问题，每条包含现象、根因和处理办法。

---

## 1. 调整权重时，status 偶尔闪出 `0/0` 和 `Degraded=True`

- **现象**：把 `canary.weight` 在 20 和 60 之间来回切换时，`kubectl get md -w` 偶尔闪现 `STABLE=0, CANARY=0, Degraded=True`，紧接着下一次 reconcile 又恢复正常。
- **根因**：`controllerutil.CreateOrUpdate` 从本地 informer cache 读取 Deployment 并提交 Update，如果此时 kube-controller-manager 的 Deployment controller 刚好更新了同一个对象，API server 会返回 `409 Conflict`。之前的逻辑把它当成普通错误直接写了 status——此时 `reconcileChildren` 提前返回，观测结构 `observation` 还没填完，导致把 `0/0` 和 `Degraded=True` 写进了集群。
- **处理与预防**：
  - 在 `Reconcile` 中对 `apierrors.IsConflict(reconcileErr)` 特殊处理：直接返回 error 交给框架退避重试，**不写 status**。
  - 其他非 Conflict 错误写 `Degraded=True` 且仍更新 `observedGeneration`，但**保留上一次的 ready 副本数**，不覆写成 `0/0`（集中在纯函数 `applyStatus` 中，配单元测试验证）。
  - 实测：weight 20 ↔ 60 连续切换 4 轮，触发 12 次 Conflict，全程无一次闪烁。

## 2. `kubectl patch` 后立刻 `kubectl wait --for=condition=Ready` 会瞬间通过

- **现象**：改完 `spec.canary.weight` 马上执行 `kubectl wait --for=condition=Ready`，命令立刻返回成功，但此时副本数还是改之前的旧值。
- **根因**：`patch` 只递增了 `metadata.generation`，controller 还没来得及 reconcile，status 里留着的还是上一版 spec 的 `Ready=True`。`kubectl wait` 不检查 `observedGeneration`。
- **处理与预防**：status 维护 `observedGeneration`，e2e 的 `waitReady()` 和 `scripts/demo.sh` 在同一次 `kubectl get` 里同时读取 `metadata.generation`、`status.observedGeneration` 和 `Ready` condition，必须同时满足 `observedGeneration == generation` 且 `Ready == True`。

## 3. `CreateOrUpdate` 每次都打印 `operation=updated`，几乎看不到 `unchanged`

- **现象**：即使 `ModelDeployment` 的 spec 没有变化，Deployment 的 `CreateOrUpdate` 也会返回 `updated`（一次滚动验证中出现 36 次 `updated`、0 次 `unchanged`）。
- **根因**：`dep.Spec.Template = podTemplateFor(...)` 整体替换了 `PodTemplateSpec`，把 API server 补上的默认值（如 `TerminationGracePeriodSeconds`、`DNSPolicy`、`RestartPolicy`）清空了；`CreateOrUpdate` 做 `DeepEqual` 对比认为发生了变化，于是每次都发 Update。
- **影响与后续**：API server 补回默认值后 Pod template 实际内容未变，Deployment 的 `generation` 不会增加，也不会触发滚动更新，但额外的 Update 会增加乐观锁 Conflict 概率。根治方式是改用 Server-Side Apply（已列入 Roadmap）。

## 4. `make run` 一切正常，部署到集群就报 `services is forbidden`

- **现象**：本地 `make run` 和 `make test`（envtest）全绿，但部署进集群后 controller 无法工作，日志持续报：
  `failed to list *v1.Service: services is forbidden: User "system:serviceaccount:modelserve-operator-system:modelserve-operator-controller-manager" cannot list resource "services"`
- **根因**：`make run` 用的是本地 kubeconfig（管理员权限），envtest 也使用管理员证书，两者都**测不到 RBAC**；集群内运行的是受 `ClusterRole` 约束的 ServiceAccount。
- **处理与预防**：
  - Controller 每操作或 `Owns()` 一种资源，都补齐对应的 `+kubebuilder:rbac` marker 并执行 `make manifests`。
  - 通过 e2e（部署真实的 controller Pod）验证 RBAC，并做过反向验证：临时删除 `services` 的 RBAC marker 后 e2e 准确在用例 1 失败。

## 5. `latest` tag 导致 kind 报 `ImagePullBackOff`，同 tag 重建不生效

- **现象**：把镜像打成 `:latest` 加载进 kind 后，Pod 仍然报 `ImagePullBackOff`；或者改完代码用相同 tag 重建并 `deploy`，集群里跑的还是旧镜像。
- **根因**：镜像 tag 为 `latest` 时，K8s 默认将 `imagePullPolicy` 设为 `Always`，会尝试去远端拉取本地构建的镜像；而相同非 `latest` tag 下 Deployment 的 spec 没变，不会触发滚动更新。
- **处理与预防**：镜像统一使用显式版本号（如 `model-server:v1`、`modelserve-operator:v0.1.0`），并在 Pod 模板中显式设置 `ImagePullPolicy: IfNotPresent`；每次迭代发布递增版本号。

## 6. 删掉 `spec.canary` 后实例永远停在 `Progressing`

- **现象**：移除 `spec.canary` 后，`-canary` Deployment 被正确删掉，stable 也扩回了全部副本，但 `ModelDeployment` 始终 `Ready=False`、`Progressing=True`。
- **根因**：`spec.canary == nil` 分支里没有把 `obs.canaryDone` 设为 `true`，导致 `obs.stableDone && obs.canaryDone` 永远为 `false`。此外，OwnerReference 只在删除父资源（`ModelDeployment`）时由 GC 级联清理，移除 `spec.canary` 时必须由 controller 主动调用 `client.IgnoreNotFound(r.Delete(...))` 删除 `<name>-canary`。
- **处理与预防**：`canary == nil` 时主动删除 `<name>-canary` 并将 `canaryDone = true`；envtest 和 e2e 都专门覆盖“移除 canary 后重新变为 Ready”的场景。

## 7. CRD marker / JSON tag 静默失效与 `omitempty` 陷阱

- **现象**：
  - `+kubebuilder:` marker 拼错时 `controller-gen` 会直接跳过而不报错；
  - `status.canaryReadyReplicas` 标了 `omitempty`，值为 `0` 时 `kubectl get -o jsonpath` 返回空字符串 `""` 而不是 `"0"`。
- **处理与预防**：
  - 每次改完 `*_types.go` 按顺序执行 `make generate manifests` → `go vet` → 检查 `git diff config/crd/bases/`。
  - 在 `modeldeployment_validation_test.go` 中用 envtest 覆盖 10 组非法值与 6 组边界值，确保 schema 校验真正生效。
  - e2e 断言 `status` 数值字段时用 `json.Unmarshal` 反序列化 `-o json`，避免 `omitempty` 带来的空字符串误判。

## 8. `make test-e2e` 卡在 `curl-metrics` 拉镜像 5 分钟超时（WSL 代理透传）

- **现象**：在 WSL2 下跑 `make test-e2e`，`curl-metrics` Pod 一直 `Pending` / `ImagePullBackOff`，事件显示：
  `proxyconnect tcp: dial tcp 127.0.0.1:12450: connect: connection refused`。
- **根因**：WSL2 从宿主机继承了 `HTTP_PROXY=http://127.0.0.1:12450`，`kind create cluster` 把该环境变量透传进了节点容器的 `containerd`。容器有独立的 network namespace，其内部的 `127.0.0.1:12450` 指向容器自己而非宿主机代理，导致所有非 `kind load` 镜像（如 `curlimages/curl:latest`、`busybox:1.36`）均无法拉取。
- **处理与预防**：删除旧集群后，清空回环代理变量再创建集群：
  ```bash
  make cleanup-test-e2e
  http_proxy= https_proxy= HTTP_PROXY= HTTPS_PROXY= all_proxy= ALL_PROXY= make test-e2e
  ```
  `scripts/demo.sh` 已内置检测：发现 `127.0.0.1`/`localhost` 代理时自动在 `kind create` 阶段清空代理变量。

## 9. e2e 集群残留时重跑：context 错指与 `ClusterRoleBinding already exists`

- **现象**：
  1. e2e 中途失败未清理集群时，下次 `setup-test-e2e` 会跳过 `kind create`，不会切换 `kubectl` current-context，若此时指向开发集群，`make undeploy`/`make uninstall` 会误删开发集群的 CRD 及所有实例。
  2. 即使 context 正确，Kubebuilder 默认脚手架的 `AfterAll` 未删除集群级的 `modelserve-operator-metrics-binding`，重跑时直接报 `already exists`。
- **处理与预防**：
  - 在 `BeforeSuite` 开头加入 `verifyKubeContext()`，强制校验 `current-context == kind-$KIND_CLUSTER`，不匹配立刻失败。
  - 在 `AfterAll` 中补上 `kubectl delete clusterrolebinding modelserve-operator-metrics-binding --ignore-not-found`。

## 10. Makefile 配方行误用空格导致静默跳过构建

- **现象**：新增 `docker-build-model-server` target 时不小心用了空格缩进，`make` 不报错但直接输出 `Nothing to be done`；因为本机已有旧镜像，`kind load` 照常成功，问题被掩盖直到检查 `make -n` 才发现。
- **处理与预防**：Makefile 配方必须使用 Tab；修改 Makefile 后用 `make -n <target>` 检查实际展开的命令。
