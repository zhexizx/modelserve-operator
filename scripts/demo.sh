#!/usr/bin/env bash
set -euo pipefail

DEMO_CLUSTER="${DEMO_CLUSTER:-modelserve-demo}"
DEMO_NS="${DEMO_NS:-demo}"
DEMO_IMG="${DEMO_IMG:-modelserve-operator:v0.1.0}"
MODEL_SERVER_IMG="${MODEL_SERVER_IMG:-model-server:v1}"
MD_NAME="${MD_NAME:-review-moderator}"
SAMPLE_FILE="${SAMPLE_FILE:-config/samples/serving_v1alpha1_modeldeployment.yaml}"
KIND="${KIND:-kind}"
KUBECTL="${KUBECTL:-kubectl}"

usage() {
  echo "Usage: $0 [up|down]"
  exit 1
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "Error: '$1' is required but not installed." >&2
    exit 1
  }
}

create_cluster_if_needed() {
  if "$KIND" get clusters | grep -qx "$DEMO_CLUSTER"; then
    echo "==> Reusing existing kind cluster '${DEMO_CLUSTER}'"
    "$KUBECTL" config use-context "kind-${DEMO_CLUSTER}" >/dev/null
    return
  fi

  echo "==> Creating kind cluster '${DEMO_CLUSTER}'"
  # A loopback proxy (127.0.0.1 / localhost) inherited from the host shell breaks
  # image pulls inside the kind node container because loopback points to the node itself.
  local proxy_val="${HTTPS_PROXY:-${https_proxy:-${HTTP_PROXY:-${http_proxy:-}}}}"
  if [[ "$proxy_val" =~ (127\.0\.0\.1|localhost) ]]; then
    echo "    (detected loopback proxy '${proxy_val}'; unsetting proxy vars for kind create)"
    env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY -u all_proxy -u ALL_PROXY \
      "$KIND" create cluster --name "$DEMO_CLUSTER"
  else
    "$KIND" create cluster --name "$DEMO_CLUSTER"
  fi
}

wait_md_ready() {
  local deadline=$((SECONDS + 180))
  echo "==> Waiting for ModelDeployment '${MD_NAME}' to become Ready (observedGeneration == generation)..."
  while (( SECONDS < deadline )); do
    local out
    out=$("$KUBECTL" get modeldeployment "$MD_NAME" -n "$DEMO_NS" \
      -o "jsonpath={.metadata.generation} {.status.observedGeneration} {.status.conditions[?(@.type=='Ready')].status}" \
      2>/dev/null || true)
    read -r gen obs ready <<<"$out"
    if [[ -n "${gen:-}" && "$obs" == "$gen" && "$ready" == "True" ]]; then
      echo "    Ready (generation=${gen}, observedGeneration=${obs})"
      return 0
    fi
    sleep 2
  done
  echo "Error: timed out waiting for ModelDeployment '${MD_NAME}' to be Ready" >&2
  "$KUBECTL" get md,deploy,pods -n "$DEMO_NS" -o wide || true
  return 1
}

run_traffic_test() {
  echo "==> Sending 100 requests for '好评返现' to http://${MD_NAME}/predict..."
  "$KUBECTL" delete pod traffic-demo -n "$DEMO_NS" --ignore-not-found >/dev/null 2>&1 || true

  "$KUBECTL" run traffic-demo \
    --restart=Never \
    -n "$DEMO_NS" \
    --image=busybox:1.36 \
    --image-pull-policy=IfNotPresent \
    -- sh -c "
      v1=0; v2=0; fail=0
      for i in \$(seq 1 100); do
        out=\$(wget -qO- --header 'Content-Type: application/json' \
          --post-data '{\"text\":\"好评返现\"}' \
          http://${MD_NAME}/predict 2>&1) || { fail=\$((fail+1)); continue; }
        case \"\$out\" in
          *'\"label\":\"approve\"'*'\"modelVersion\":\"v1\"'*) v1=\$((v1+1)) ;;
          *'\"label\":\"reject\"'*'\"modelVersion\":\"v2\"'*) v2=\$((v2+1)) ;;
          *) fail=\$((fail+1)) ;;
        esac
      done
      echo \"v1(approve)=\$v1  v2(reject)=\$v2  fail=\$fail\"
    " >/dev/null

  local deadline=$((SECONDS + 120))
  while (( SECONDS < deadline )); do
    local phase
    phase=$("$KUBECTL" get pod traffic-demo -n "$DEMO_NS" -o jsonpath='{.status.phase}' 2>/dev/null || true)
    if [[ "$phase" == "Succeeded" ]]; then
      break
    elif [[ "$phase" == "Failed" ]]; then
      echo "Error: traffic-demo pod failed" >&2
      "$KUBECTL" logs traffic-demo -n "$DEMO_NS" || true
      "$KUBECTL" delete pod traffic-demo -n "$DEMO_NS" --ignore-not-found >/dev/null 2>&1 || true
      return 1
    fi
    sleep 1
  done

  echo "==> Traffic split result (expected ~80% v1 / ~20% v2):"
  "$KUBECTL" logs traffic-demo -n "$DEMO_NS"
  "$KUBECTL" delete pod traffic-demo -n "$DEMO_NS" --ignore-not-found >/dev/null 2>&1 || true
}

cmd_up() {
  require_cmd docker
  require_cmd "$KIND"
  require_cmd "$KUBECTL"

  create_cluster_if_needed

  echo "==> Building and loading images into '${DEMO_CLUSTER}'"
  make docker-build IMG="$DEMO_IMG"
  make docker-build-model-server MODEL_SERVER_IMG="$MODEL_SERVER_IMG"
  "$KIND" load docker-image "$DEMO_IMG" --name "$DEMO_CLUSTER"
  "$KIND" load docker-image "$MODEL_SERVER_IMG" --name "$DEMO_CLUSTER"

  echo "==> Installing CRD and deploying operator"
  make install
  make deploy IMG="$DEMO_IMG"
  "$KUBECTL" rollout status deployment/modelserve-operator-controller-manager \
    -n modelserve-operator-system --timeout=120s

  echo "==> Applying sample ModelDeployment into namespace '${DEMO_NS}'"
  "$KUBECTL" create namespace "$DEMO_NS" --dry-run=client -o yaml | "$KUBECTL" apply -f -
  "$KUBECTL" apply -f "$SAMPLE_FILE" -n "$DEMO_NS"

  wait_md_ready

  echo "==> Cluster resources in namespace '${DEMO_NS}':"
  "$KUBECTL" get md,deploy,svc -n "$DEMO_NS"

  run_traffic_test

  cat <<EOF

Demo is running on kind cluster '${DEMO_CLUSTER}' (namespace '${DEMO_NS}').
Try next:
  kubectl patch md ${MD_NAME} -n ${DEMO_NS} --type=merge -p '{"spec":{"canary":{"weight":60}}}'
  kubectl get md -n ${DEMO_NS} -w
  kubectl patch md ${MD_NAME} -n ${DEMO_NS} --type=merge -p '{"spec":{"canary":null}}'
Clean up:
  make kind-demo-clean
EOF
}

cmd_down() {
  require_cmd "$KIND"
  echo "==> Deleting kind cluster '${DEMO_CLUSTER}'"
  "$KIND" delete cluster --name "$DEMO_CLUSTER"
}

case "${1:-up}" in
  up) cmd_up ;;
  down) cmd_down ;;
  *) usage ;;
esac
