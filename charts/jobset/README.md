# jobset

![Version: 0.13.0](https://img.shields.io/badge/Version-0.13.0-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: 0.13.0](https://img.shields.io/badge/AppVersion-0.13.0-informational?style=flat-square)

A Helm chart for deploying JobSet controller and webhook on Kubernetes.

**Homepage:** <https://github.com/kubernetes-sigs/jobset>

## Introduction

This Helm chart installs the JobSet controller and webhook to your Kubernetes cluster. JobSet is a Kubernetes controller that manages groups of related Jobs as a single unit.

## Prerequisites

- Helm >= 3
- Kubernetes >= 1.27

## Usage

### Install from registry.k8s.io

You can obtain the helm chart from `registry.k8s.io`.

```shell
helm install [RELEASE_NAME] oci://registry.k8s.io/jobset/charts/jobset --version 0.13.0
```

The version is necessary as there is not a latest tag in this repository.

### Install the chart

```shell
helm install [RELEASE_NAME] charts/jobset
```

For example, if you want to create a release with name `jobset` in the `jobset-system` namespace:

```shell
helm install jobset charts/jobset \
    --namespace jobset-system \
    --create-namespace
```

Note that by passing the `--create-namespace` flag to the `helm install` command, `helm` will create the release namespace if it does not exist.

See [helm install](https://helm.sh/docs/helm/helm_install) for command documentation.

### Upgrade the chart

```shell
helm upgrade [RELEASE_NAME] charts/jobset-system [flags]
```

The chart installs the JobSet CRD from `templates/`, so `helm upgrade` also upgrades the CRD and
points its conversion webhook at the release. Charts before this change installed the CRD from
`crds/`, which leaves it unowned by the release, so the first upgrade from such a chart fails with
an `invalid ownership metadata` error. Let the release adopt the CRD once before upgrading:

```shell
kubectl label crd jobsets.jobset.x-k8s.io app.kubernetes.io/managed-by=Helm --overwrite
kubectl annotate crd jobsets.jobset.x-k8s.io \
  meta.helm.sh/release-name=[RELEASE_NAME] \
  meta.helm.sh/release-namespace=[RELEASE_NAMESPACE] --overwrite
```

See [helm upgrade](https://helm.sh/docs/helm/helm_upgrade) for command documentation.

### Roll back the chart

The CRD has `helm.sh/resource-policy: keep`, so Helm never deletes it. `helm rollback` to a chart
that installs the CRD from `crds/` puts back the older controller but leaves this CRD serving
`v1` and sending conversions to that older controller, which was not built for `v1`. Put back the
older CRD right after the rollback:

```shell
helm rollback [RELEASE_NAME] [REVISION]
helm show crds oci://registry.k8s.io/jobset/charts/jobset --version [OLD_VERSION] \
  | kubectl replace -f -
```

`kubectl replace` drops the Helm ownership metadata, so run the label and annotate commands above
again before the next `helm upgrade`.

### Uninstall the chart

```shell
helm uninstall [RELEASE_NAME]
```

This removes all the Kubernetes resources associated with the chart and deletes the release. The JobSet CRD has `helm.sh/resource-policy: keep`, so it and every JobSet stay in the cluster. `v1` requests can fail until you install the chart again with the same release name and namespace. To remove JobSet completely, run `kubectl delete crd jobsets.jobset.x-k8s.io`, which also deletes every JobSet.

See [helm uninstall](https://helm.sh/docs/helm/helm_uninstall) for command documentation.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| nameOverride | string | `""` | String to partially override release name. |
| fullnameOverride | string | `""` | String to fully override release name. |
| commonLabels | object | `{}` | Common labels to add to the jobset resources. |
| image.repository | string | `"us-central1-docker.pkg.dev/k8s-staging-images/jobset/jobset"` | Image repository. |
| image.pullPolicy | string | `"Always"` | Image pull policy. |
| image.pullSecrets | list | `[]` | Image pull secrets for private image registry. |
| image.tag | string | `"main"` |  |
| controller.replicas | int | `2` | Replicas of the jobset controller deployment. Every JobSet request through the v1 API goes through the conversion webhook served by these Pods, so keep at least 2 so the webhook stays available while one Pod restarts. |
| controller.leaderElection.enable | bool | `true` | Whether to enable leader election for jobset controller. |
| controller.clientConnection.qps | int | `500` | QPS is the number of queries per second allowed for K8S api server connection. |
| controller.clientConnection.burst | int | `500` | Burst allows extra queries to accumulate when a client is exceeding its rate. |
| controller.featureGates | object | `{}` | Feature gates of the jobset controller, as a map of feature name to enablement status. See https://github.com/kubernetes-sigs/jobset/blob/main/pkg/features/features.go for the available features. |
| controller.annotations | object | `{}` | Annotations to add to the jobset controller deployment. |
| controller.env | list | `[]` | Environment variables of the jobset controller container. |
| controller.envFrom | list | `[]` | Environment variable sources of the jobset controller container. |
| controller.volumeMounts | list | `[]` | Volume mounts of the jobset controller container. |
| controller.resources | object | `{"limits":{"cpu":2,"memory":"4Gi"},"requests":{"cpu":"500m","memory":"128Mi"}}` | Resources of the jobset controller container. |
| controller.securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true}` | Security context of the jobset controller container. |
| controller.volumes | list | `[]` | Volumes of the jobset controller pods. |
| controller.nodeSelector | object | `{}` | Node selector of the jobset controller pods. |
| controller.affinity | object | `{}` | Affinity of the jobset controller pods. |
| controller.tolerations | list | `[]` | Tolerations of the jobset controller pods. |
| controller.priorityClassName | string | `""` | Priority class name of the jobset controller pods. |
| controller.podAnnotations | object | `{}` | Annotations to add to the jobset controller pods. |
| controller.podSecurityContext | object | `{"runAsNonRoot":true,"seccompProfile":{"type":"RuntimeDefault"}}` | Security context of all jobset controller containers. |
| controller.hostNetwork | bool | `false` | Run the controller/webhook Pods on the node's network namespace instead of the overlay CNI. |
| controller.podDisruptionBudget.enabled | bool | `true` | Enable PodDisruptionBudget for the controller. |
| controller.podDisruptionBudget.minAvailable | int | `1` | Minimum number of controller pods that must be available during voluntary disruptions. If maxUnavailable is set, this value is ignored. |
| controller.podDisruptionBudget.maxUnavailable | int | `nil` | Maximum number of controller pods that can be unavailable during voluntary disruptions. Takes precedence over minAvailable if set. |
| certManager.enable | bool | `false` | Whether to use cert-manager to generate certificates for the jobset webhook. |
| certManager.issuerRef | object | `{}` | The reference to the issuer. If empty, self-signed issuer will be created and used. |
| prometheus.enable | bool | `false` | Whether to enable Prometheus metrics exporting. |
| prometheus.prometheusNamespace | string | `"monitoring"` |  |
| prometheus.prometheusClientCertSecretName | string | `""` |  |

## Maintainers

| Name | Url |
| ---- | --- |
| ahg-g | <https://github.com/ahg-g> |
| andreyvelich | <https://github.com/andreyvelich> |
| GiuseppeTT | <https://github.com/GiuseppeTT> |
| kannon92 | <https://github.com/kannon92> |
