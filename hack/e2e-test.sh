export KUSTOMIZE=$PWD/bin/kustomize
export GINKGO=$PWD/bin/ginkgo
export KIND=$PWD/bin/kind
# E2E tests for Kind can use jobset-system
# For testing against existing clusters, one needs to set this environment variable
export NAMESPACE="jobset-system"
export JOBSET_E2E_TESTS_DUMP_NAMESPACE=true
# E2E config folder to use (defaults to "default")
export E2E_TARGET_FOLDER="${E2E_TARGET_FOLDER:-default}"
# Excludes ./test/e2e/scheduling/..., which requires a WAS-enabled cluster
# and is run separately via test-e2e-scheduling.sh / make test-e2e-kind-scheduling.
export E2E_TEST_PATH="${E2E_TEST_PATH:-./test/e2e ./test/e2e/customconfigs/...}"
K8S_VERSION="${E2E_KIND_VERSION##*:}"

# Use a temporary KUBECONFIG so that the script does not mess with the current user's kubeconfig.
KUBECONFIG=""

function cleanup {
    if [ $USE_EXISTING_CLUSTER == 'false' ] 
    then
        if [ ! -d "$ARTIFACTS" ]; then
            mkdir -p "$ARTIFACTS"
        fi
        kubectl logs -n jobset-system -l control-plane=controller-manager -c manager --prefix --tail=-1 > $ARTIFACTS/jobset-controller-manager.log || true
        kubectl describe pods -n jobset-system > $ARTIFACTS/jobset-system-pods.log || true
        $KIND export logs $ARTIFACTS || true
        $KIND delete cluster --name $KIND_CLUSTER_NAME || { echo "You need to run make kind-image-build before this script"; exit -1; }
        rm "$KUBECONFIG"
    fi
    (cd config/components/manager && $KUSTOMIZE edit set image controller=us-central1-docker.pkg.dev/k8s-staging-images/jobset/jobset:main)
}

function build_node_image {

    if [ $USE_EXISTING_CLUSTER == 'false' ] 
    then
	   $KIND build node-image $K8S_VERSION --image jobset/kind-node:${K8S_VERSION}
    fi
}
function startup {
    if [ $USE_EXISTING_CLUSTER == 'false' ] 
    then
        KUBECONFIG="$(mktemp)"
        if [ -z "$KUBECONFIG" ]; then
            echo "Failed to generate temporary KUBECONFIG" 1>&2
            exit 1
        fi
        export KUBECONFIG
        $KIND create cluster --name $KIND_CLUSTER_NAME --image jobset/kind-node:${K8S_VERSION}  --wait 1m
        kubectl get nodes > $ARTIFACTS/kind-nodes.log || true
        kubectl describe pods -n kube-system > $ARTIFACTS/kube-system-pods.log || true
    fi
}
function kind_load {
    $KIND load docker-image $IMAGE_TAG --name $KIND_CLUSTER_NAME
    if [[ -n "${JOBSET_UPGRADE_FROM_VERSION:-}" ]]; then
        # Preloading is best effort: kind load can fail on multi-platform
        # images, and the node can still pull the release from registry.k8s.io.
        { docker pull "$JOBSET_OLD_VERSION_IMAGE" && \
          $KIND load docker-image "$JOBSET_OLD_VERSION_IMAGE" --name $KIND_CLUSTER_NAME; } || \
          echo "Could not preload $JOBSET_OLD_VERSION_IMAGE; the node will pull it"
    fi
}
function jobset_deploy {
    echo "cd config/components/manager && $KUSTOMIZE edit set image controller=$IMAGE_TAG"
    (cd config/components/manager && $KUSTOMIZE edit set image controller=$IMAGE_TAG)
    echo "kubectl apply --server-side -k test/e2e/config/$E2E_TARGET_FOLDER"
    kubectl apply --server-side -k test/e2e/config/$E2E_TARGET_FOLDER
}
# Upgrade test mode, modeled on Kueue's upgrade e2e: install a released JobSet,
# create JobSets with it, then roll forward to the image under test.
if [[ -n "${JOBSET_UPGRADE_FROM_VERSION:-}" ]]; then
    export JOBSET_OLD_VERSION_MANIFEST="https://github.com/kubernetes-sigs/jobset/releases/download/${JOBSET_UPGRADE_FROM_VERSION}/manifests.yaml"
    # Use the released image from registry.k8s.io (not the staging registry)
    # so upgrade tests don't break when staging images expire.
    export JOBSET_OLD_VERSION_IMAGE="registry.k8s.io/jobset/jobset:${JOBSET_UPGRADE_FROM_VERSION}"
fi
# $1 attempts, remaining args: command to run
function retry {
    local attempts=$1
    shift
    for ((i = 1; i <= attempts; i++)); do
        if "$@"; then
            return 0
        fi
        echo "Attempt $i/$attempts failed: $*"
        sleep 5
    done
    return 1
}
function wait_for_jobset_controller {
    kubectl -n "$NAMESPACE" rollout status deployment/jobset-controller-manager --timeout=5m || return 1

    # Dry run to make sure the webhooks are reachable before creating JobSets.
    local probe_manifest
    probe_manifest=$(mktemp)
    cat >"${probe_manifest}" <<'EOF_PROBE'
apiVersion: jobset.x-k8s.io/v1alpha2
kind: JobSet
metadata:
  name: webhook-probe
  namespace: default
spec:
  replicatedJobs:
  - name: probe
    template:
      spec:
        template:
          spec:
            restartPolicy: Never
            containers:
            - name: probe
              image: busybox:latest
EOF_PROBE
    retry 30 kubectl create --dry-run=server -f "${probe_manifest}"
    local rc=$?
    rm -f "${probe_manifest}"
    return $rc
}
function upgrade_test_flow {
    local old_version="${JOBSET_UPGRADE_FROM_VERSION}"
    local manifest

    echo "Upgrade Test: $old_version -> current"
    echo "Old image: $JOBSET_OLD_VERSION_IMAGE"
    echo "New image: $IMAGE_TAG"

    # Step 1: Install old version using the released image from registry.k8s.io
    echo "Installing $old_version..."
    echo "  Manifest URL: ${JOBSET_OLD_VERSION_MANIFEST}"
    manifest=$(retry 5 curl -fsSL "${JOBSET_OLD_VERSION_MANIFEST}") || return 1
    printf '%s\n' "${manifest}" | \
      sed 's|imagePullPolicy: Always|imagePullPolicy: IfNotPresent|g' | \
      kubectl apply --server-side -f - || return 1

    wait_for_jobset_controller || return 1
    echo "$old_version ready"

    # Step 2: Create test resources
    echo "Creating test resources..."
    kubectl apply -f - <<EOF_NS || return 1
apiVersion: v1
kind: Namespace
metadata:
  name: jobset-upgrade-test
EOF_NS

    kubectl apply -f - <<EOF_RESOURCES || return 1
apiVersion: jobset.x-k8s.io/v1alpha2
kind: JobSet
metadata:
  name: upgrade-test-completed
  namespace: jobset-upgrade-test
spec:
  replicatedJobs:
  - name: workers
    replicas: 2
    template:
      spec:
        backoffLimit: 0
        template:
          spec:
            restartPolicy: Never
            containers:
            - name: main
              image: busybox:latest
              command: ["true"]
---
apiVersion: jobset.x-k8s.io/v1alpha2
kind: JobSet
metadata:
  name: upgrade-test-suspended
  namespace: jobset-upgrade-test
spec:
  suspend: true
  replicatedJobs:
  - name: workers
    replicas: 2
    template:
      spec:
        backoffLimit: 0
        template:
          spec:
            restartPolicy: Never
            containers:
            - name: main
              image: busybox:latest
              command: ["true"]
---
# InOrder and restartStrategy have no v1 field, so the upgrade test reads and
# updates this JobSet through v1.
apiVersion: jobset.x-k8s.io/v1alpha2
kind: JobSet
metadata:
  name: upgrade-test-in-order
  namespace: jobset-upgrade-test
spec:
  startupPolicy:
    startupPolicyOrder: InOrder
  failurePolicy:
    maxRestarts: 1
    restartStrategy: BlockingRecreate
  replicatedJobs:
  - name: leader
    replicas: 1
    template:
      spec:
        backoffLimit: 0
        template:
          spec:
            restartPolicy: Never
            containers:
            - name: main
              image: busybox:latest
              command: ["true"]
  - name: workers
    replicas: 2
    template:
      spec:
        backoffLimit: 0
        template:
          spec:
            restartPolicy: Never
            containers:
            - name: main
              image: busybox:latest
              command: ["true"]
EOF_RESOURCES
    kubectl -n jobset-upgrade-test wait --for=condition=Completed jobset/upgrade-test-completed --timeout=5m || return 1
    kubectl -n jobset-upgrade-test wait --for=condition=Completed jobset/upgrade-test-in-order --timeout=5m || return 1
    echo "Resources created"

    # Step 3: Upgrade to current (rolling update)
    echo "Upgrading to current..."
    (cd config/components/manager && $KUSTOMIZE edit set image controller=$IMAGE_TAG)
    kubectl apply --server-side --force-conflicts -k test/e2e/config/$E2E_TARGET_FOLDER || return 1

    # Wait for the rolling update to complete.
    echo "Waiting for rolling update to complete..."
    wait_for_jobset_controller || return 1
    echo "Upgrade complete (rolling update finished)"
}
trap cleanup EXIT
build_node_image
startup
kind_load
if [[ -n "${JOBSET_UPGRADE_FROM_VERSION:-}" ]]; then
    upgrade_test_flow || { echo "Upgrade test setup failed"; exit 1; }
else
    jobset_deploy
fi
$GINKGO --junit-report=junit.xml --output-dir="$ARTIFACTS" -v --skip-package=scheduling $E2E_TEST_PATH
