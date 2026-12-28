package webhooks

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	schedulingv1alpha3 "k8s.io/api/scheduling/v1alpha3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/features"
)

// TestPodTemplate is the default pod template spec used for testing.
var TestPodTemplate = corev1.PodTemplateSpec{
	Spec: corev1.PodSpec{
		RestartPolicy: "Never",
		Containers: []corev1.Container{
			{
				Name:  "test-container",
				Image: "busybox:latest",
			},
		},
	},
}

type jobSetDefaultingTestCase struct {
	name                          string
	js                            *jobset.JobSet
	want                          *jobset.JobSet
	enableWorkloadAwareScheduling bool
}

func TestJobSetDefaulting(t *testing.T) {
	defaultSuccessPolicy := &jobset.SuccessPolicy{Operator: jobset.OperatorAll}
	defaultStartupPolicy := &jobset.StartupPolicy{StartupPolicyOrder: jobset.AnyOrder}
	defaultNetwork := &jobset.Network{EnableDNSHostnames: ptr.To(true), PublishNotReadyAddresses: ptr.To(true)}

	jobCompletionTests := []jobSetDefaultingTestCase{
		{
			name: "job completion mode is unset",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: TestPodTemplate,
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
		{
			name: "job completion mode is set to non-indexed",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	enablingDNSHostnameTests := []jobSetDefaultingTestCase{
		{
			name: "enableDNSHostnames is unset",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
		{
			name: "enableDNSHostnames is false",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       &jobset.Network{EnableDNSHostnames: ptr.To(false)},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       &jobset.Network{EnableDNSHostnames: ptr.To(false), PublishNotReadyAddresses: ptr.To(true)},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	publishNotReadyNetworkAddresessTests := []jobSetDefaultingTestCase{
		{
			name: "PublishNotReadyNetworkAddresess is false",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       &jobset.Network{PublishNotReadyAddresses: ptr.To(false)},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       &jobset.Network{EnableDNSHostnames: ptr.To(true), PublishNotReadyAddresses: ptr.To(false)},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
		{
			name: "PublishNotReadyNetworkAddresess is true",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       &jobset.Network{EnableDNSHostnames: ptr.To(false), PublishNotReadyAddresses: ptr.To(true)},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       &jobset.Network{EnableDNSHostnames: ptr.To(false), PublishNotReadyAddresses: ptr.To(true)},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	podRestartTests := []jobSetDefaultingTestCase{
		{
			name: "pod restart policy unset",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyOnFailure,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
		{
			name: "pod restart policy set",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	successPolicyTests := []jobSetDefaultingTestCase{
		{
			name: "success policy unset",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					StartupPolicy: defaultStartupPolicy,
					SuccessPolicy: defaultSuccessPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
		{
			name: "success policy operator set, replicatedJobNames unset",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAny,
					},
					Network:       defaultNetwork,
					StartupPolicy: defaultStartupPolicy,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAny,
					},
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	startupPolicyTests := []jobSetDefaultingTestCase{
		{
			name: "startup policy order InOrder set",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAny,
					},
					Network: defaultNetwork,
					StartupPolicy: &jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAny,
					},
					StartupPolicy: &jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					},
					Network: defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											RestartPolicy: corev1.RestartPolicyAlways,
										},
									},
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	managedByTests := []jobSetDefaultingTestCase{
		{
			name: "managedBy field is left nil",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
				},
			},
		},
		{
			name: "when provided, managedBy field is preserved",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To("other-controller"),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To("other-controller"),
				},
			},
		},
	}

	failurePolicyRuleNameTests := []jobSetDefaultingTestCase{
		{
			name: "failure policy rule name is defaulted when: there is one rule and it does not have a name",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: make([]jobset.FailurePolicyRule, 1),
					},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "failurePolicyRule0"},
						},
					},
				},
			},
		},
		{
			name: "failure policy rule name is defaulted when: there are two rules, the first rule has a name, the second rule does not have a name",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "ruleWithAName"},
							{},
						},
					},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "ruleWithAName"},
							{Name: "failurePolicyRule1"},
						},
					},
				},
			},
		},
	}

	volumeRetentionPolicyTests := []jobSetDefaultingTestCase{
		{
			name: "volumeClaimPolicy retentionPolicy is defaulted to Delete when nil",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
								},
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template:       TestPodTemplate,
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
								},
							},
						},
					},
					ManagedBy: ptr.To(jobset.JobSetControllerName),
				},
			},
		},
	}

	testGroups := [][]jobSetDefaultingTestCase{
		jobCompletionTests,
		enablingDNSHostnameTests,
		publishNotReadyNetworkAddresessTests,
		podRestartTests,
		successPolicyTests,
		startupPolicyTests,
		managedByTests,
		failurePolicyRuleNameTests,
		volumeRetentionPolicyTests,
	}

	// Scheduling defaulting test: verify Gang policy is defaulted when scheduling is set but policy is nil.
	schedulingDefaultingTests := []jobSetDefaultingTestCase{
		{
			name: "scheduling policy defaults to Gang when scheduling block is present but policy is nil",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
						},
					},
				},
			},
			enableWorkloadAwareScheduling: true,
		},
		{
			// Scheduling defaulting must be a no-op when the feature gate is disabled,
			// even though spec.scheduling is set, so it produces no side effects such
			// as a JobSet that only differs from the input by defaulted scheduling
			// fields is never admitted while the gate is off.
			name: "scheduling not defaulted when JobSetWorkloadAwareSchedulingAPI feature gate is disabled",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{},
				},
			},
			enableWorkloadAwareScheduling: false,
		},
		{
			// The webhook never persists a derived Gang minCount into the
			// immutable spec (minCount is controller-computed at compile time)
			// and sets no auto-defaulted annotation, so a per-Job scheduling
			// block is left untouched by defaulting.
			name: "webhook does not persist Job gang minCount into spec",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:    ptr.To[int32](3),
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								Job: &jobset.JobScheduling{
									SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{
										Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{},
									},
								},
							},
						},
					},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:    ptr.To[int32](3),
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						// Left exactly as provided: no minCount persisted, no annotation.
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								Job: &jobset.JobScheduling{
									SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{
										Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{},
									},
								},
							},
						},
					},
				},
			},
			enableWorkloadAwareScheduling: true,
		},
		{
			name: "scheduling not defaulted when nil",
			js: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
				},
			},
			want: &jobset.JobSet{
				Spec: jobset.JobSetSpec{
					SuccessPolicy: defaultSuccessPolicy,
					StartupPolicy: defaultStartupPolicy,
					Network:       defaultNetwork,
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Template:       TestPodTemplate,
								},
							},
						},
					},
				},
			},
		},
	}
	testGroups = append(testGroups, schedulingDefaultingTests)

	var testCases []jobSetDefaultingTestCase
	for _, testGroup := range testGroups {
		testCases = append(testCases, testGroup...)
	}

	fakeClient := fake.NewFakeClient()
	webhook := &jobSetWebhook{client: fakeClient}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, tc.enableWorkloadAwareScheduling)
			obj := tc.js.DeepCopyObject()
			if err := webhook.Default(context.TODO(), obj.(*jobset.JobSet)); err != nil {
				t.Errorf("unexpected error defaulting jobset: %v", err)
			}
			if diff := cmp.Diff(tc.want, obj.(*jobset.JobSet)); diff != "" {
				t.Errorf("unexpected jobset defaulting: (-want/+got): %s", diff)
			}
		})
	}
}

type validationTestCase struct {
	name                          string
	enableInPlaceRestart          bool
	enableRestartJob              bool
	enableActiveDeadlineSeconds   bool
	enableWorkloadAwareScheduling bool
	enableGangOfGangs             bool
	js                            *jobset.JobSet
	want                          error
	existingObjs                  []runtime.Object // objects to pre-populate in the fake client
}

// TestValidateCreate tests the ValidateCreate method of the jobset webhook.
// Each test case specifies a list of expected errors.
// For each test case, the function TestValidateCreate checks that each
// expected error is present in the list of errors returned by
// ValidateCreate. It is okay if ValidateCreate returns errors
// beyond the expected errors.
func TestValidateCreate(t *testing.T) {
	managedByFieldPath := field.NewPath("spec", "managedBy")

	notDomainPrefixedPathControllerName := "notDomainPrefixedPathControllerName"
	var notDomainPrefixedPathControllerErrors []error
	for _, err := range validation.IsDomainPrefixedPath(managedByFieldPath, notDomainPrefixedPathControllerName) {
		notDomainPrefixedPathControllerErrors = append(notDomainPrefixedPathControllerErrors, err)
	}

	maxManagedByLength := 63
	tooLongControllerName := "foo.bar/" + strings.Repeat("a", maxManagedByLength)
	tooLongControllerNameError := field.TooLongMaxLength(managedByFieldPath, tooLongControllerName, maxManagedByLength)

	validObjectMeta := metav1.ObjectMeta{
		Name: "js",
	}

	validPodTemplateSpec := corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "test",
					Image: "bash:latest",
				},
			},
		},
	}

	uncategorizedTests := []validationTestCase{
		{
			name: "generateName that produces overlong child job names is rejected",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: strings.Repeat("a", 49) + "-",
				},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "worker",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				errors.New(jobNameTooLongErrorMsg),
			),
		},
		{
			name: "generateName that produces overlong PVC names is rejected",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: strings.Repeat("a", 49) + "-",
				},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "worker",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "datasets",
															MountPath: "/mnt/data",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "datasets",
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(
				errors.New("VolumeClaimPolicies template name is too long"),
			),
		},
		{
			name: "number of pods exceeds the limit",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "test-jobset-replicated-job-0",
							GroupName: "default",
							Replicas:  math.MaxInt32,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](math.MaxInt32),
									Template:    validPodTemplateSpec,
								},
							},
						},
						{
							Name:      "test-jobset-replicated-job-1",
							GroupName: "default",
							Replicas:  math.MinInt32,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](math.MinInt32),
									Template:    validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				fmt.Errorf("the product of replicas and parallelism must not exceed 2147483647 for replicatedJob 'test-jobset-replicated-job-0'"),
				fmt.Errorf("the product of replicas and parallelism must not exceed 2147483647 for replicatedJob 'test-jobset-replicated-job-1'"),
			),
		},
		{
			name: "number of pods within the limit",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "test-jobset-replicated-job-0",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(),
		},
		{
			name: "success policy has non matching replicated job",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "test-jobset-replicated-job-0",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator:             jobset.OperatorAll,
						TargetReplicatedJobs: []string{"does not exist"},
					},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid replicatedJob name 'does not exist' does not appear in .spec.ReplicatedJobs"),
			),
		},
		{
			name: "network has invalid dns name",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Network: &jobset.Network{
						EnableDNSHostnames: ptr.To(true),
						Subdomain:          strings.Repeat("a", 64),
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "test-jobset-replicated-job-0",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				errors.New(subdomainTooLongErrMsg),
			),
		},
		{
			name: "jobset name with invalid character",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "username.llama65b",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				fmt.Errorf("a DNS-1035 label must consist of lower case alphanumeric characters or '-', start with an alphabetic character, and end with an alphanumeric character (e.g. 'my-name',  or 'abc-123', regex used for validation is '[a-z]([-a-z0-9]*[a-z0-9])?')"),
			),
		},
		{
			name: "group name is not DNS 1035 compliant",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: strings.Repeat("a", 64),
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				errors.New(groupNameTooLongErrorMsg),
			),
		},
		{
			name: "jobset name will result in job name being too long",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: strings.Repeat("a", 62),
				},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  101,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				errors.New(jobNameTooLongErrorMsg),
			),
		},
		{
			name: "jobset name will result in a pod name being too long",
			js: &jobset.JobSet{
				TypeMeta: metav1.TypeMeta{
					Kind:       "JobSet",
					APIVersion: "jobset.x-k8s.io/v1alpha2",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: strings.Repeat("a", 56),
				},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
									Template:       validPodTemplateSpec,
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{
						Operator: jobset.OperatorAll,
					},
				},
			},
			want: errors.Join(
				errors.New(podNameTooLongErrorMsg),
			),
		},
	}

	jobsetControllerNameTests := []validationTestCase{
		{
			name: "jobset controller name is not a domain-prefixed path",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ManagedBy: ptr.To(notDomainPrefixedPathControllerName),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				notDomainPrefixedPathControllerErrors...,
			),
		},
		{
			name: "jobset controller name is too long",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ManagedBy: ptr.To(tooLongControllerName),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				tooLongControllerNameError,
			),
		},
		{
			name: "jobset controller name is set and valid",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ManagedBy: ptr.To(jobset.JobSetControllerName),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(),
		},
		{
			name: "jobset controller name is unset",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(),
		},
	}

	failurePolicyTests := []validationTestCase{
		{
			name: "failure policy rule name is valid",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "superAwesomeFailurePolicyRule"},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(),
		},
		{
			name: "jobset failure policy has an invalid on job failure reason",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:              jobset.FailJobSet,
								OnJobFailureReasons: []string{"fakeReason"},
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid job failure reason '%s' in failure policy is not a recognized job failure reason", "fakeReason"),
			),
		},
		{
			name: "jobset failure policy has an invalid on job failure message pattern",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Name:                        "invalidPattern",
								Action:                      jobset.FailJobSet,
								OnJobFailureMessagePatterns: []string{"^valid pattern.*", "(unclosed"},
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid job failure message pattern '%s' in failure policy: error parsing regexp: missing closing ): `(unclosed`", "(unclosed"),
			),
		},
		{
			name: "jobset failure policy has valid on job failure message patterns",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Name:                        "validPatterns",
								Action:                      jobset.FailJobSet,
								OnJobFailureMessagePatterns: []string{"^job failed because.*", ".*bug.*"},
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: nil,
		},
		{
			name: "jobset failure policy has an invalid replicated job",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						MaxRestarts: 1,
						Rules: []jobset.FailurePolicyRule{
							{
								Action:               jobset.FailJobSet,
								TargetReplicatedJobs: []string{"fakeReplicatedJob"},
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid replicatedJob name '%s' in failure policy does not appear in .spec.ReplicatedJobs", "fakeReplicatedJob"),
			),
		},
		{
			name: "jobset failure policy rule name is 0 characters long a.k.a unset",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: make([]jobset.FailurePolicyRule, 1),
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid failure policy rule name of length %v, the rule name must be at least %v characters long and at most %v characters long", 0, minRuleNameLength, maxRuleNameLength),
			),
		},
		{
			name: "jobset failure policy rule name is greater than 128 characters long",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: strings.Repeat("a", 129)},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid failure policy rule name of length %v, the rule name must be at least %v characters long and at most %v characters long", 129, minRuleNameLength, maxRuleNameLength),
			),
		},
		{
			name: "there are two failure policy rules with the same name",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "repeatedRuleName"},
							{Name: "repeatedRuleName"},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("rule names are not unique, rules with indices %v all have the same name '%v'", []int{0, 1}, "repeatedRuleName"),
			),
		},
		{
			name: "failure policy rule name does not start with an alphabetic character",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "1ruleToRuleThemAll"},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid failure policy rule name '%v', a failure policy rule name must start with an alphabetic character, optionally followed by a string of alphanumeric characters or '_,:', and must end with an alphanumeric character or '_'", "1ruleToRuleThemAll"),
			),
		},
		{
			name: "failure policy rule name does not end with an alphanumeric nor '_'",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{Name: "ruleToRuleThemAll,"},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("invalid failure policy rule name '%v', a failure policy rule name must start with an alphabetic character, optionally followed by a string of alphanumeric characters or '_,:', and must end with an alphanumeric character or '_'", "ruleToRuleThemAll,"),
			),
		},
		{
			name: "coordinator replicated job does not exist",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: "fake-rjob",
						JobIndex:      0,
						PodIndex:      0,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "replicatedjob-a",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
						{
							Name:      "replicatedjob-b",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("coordinator replicatedJob fake-rjob does not exist"),
			),
		},
		{
			name: "coordinator replicated job missing completions",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: "replicatedjob-a",
						JobIndex:      0,
						PodIndex:      0,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "replicatedjob-a",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
						{
							Name:      "replicatedjob-b",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("job for coordinator pod must be indexed completion mode, and completions number must be set"),
			),
		},
		{
			name: "coordinator job index invalid",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: "replicatedjob-a",
						JobIndex:      2,
						PodIndex:      0,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "replicatedjob-a",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
						{
							Name:      "replicatedjob-b",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("coordinator job index 2 is invalid for replicatedJob replicatedjob-a"),
			),
		},
		{
			name: "coordinator pod index invalid",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: "replicatedjob-a",
						JobIndex:      0,
						PodIndex:      2,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "replicatedjob-a",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
						{
							Name:      "replicatedjob-b",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(2)),
									Parallelism:    ptr.To(int32(2)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("coordinator pod index 2 is invalid for replicatedJob replicatedjob-a job index 0"),
			),
		},
		{
			name: "coordinator label value is too long due to long JobSet name",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: strings.Repeat("a", 60),
				},
				Spec: jobset.JobSetSpec{
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: "replicatedjob-a",
						JobIndex:      0,
						PodIndex:      0,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "replicatedjob-a",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: fmt.Errorf("spec will lead to invalid label value"),
		},
		{
			name: "coordinator label value is too long due to long ReplicatedJob name",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: "jobset",
				},
				Spec: jobset.JobSetSpec{
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: strings.Repeat("a", 60),
						JobIndex:      0,
						PodIndex:      0,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      strings.Repeat("a", 60),
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: fmt.Errorf("spec will lead to invalid label value"),
		},
		{
			name: "coordinator label value is too long due to long SubDomain",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: "jobset",
				},
				Spec: jobset.JobSetSpec{
					Network: &jobset.Network{
						Subdomain: strings.Repeat("a", 60),
					},
					Coordinator: &jobset.Coordinator{
						ReplicatedJob: "replicatedjob-a",
						JobIndex:      0,
						PodIndex:      0,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "replicatedjob-a",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: fmt.Errorf("spec will lead to invalid label value"),
		},
		{
			name:             "jobset failure policy rule has RestartJob action and a replicated job with replicas > 1024",
			enableRestartJob: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1025,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{
								Action: jobset.RestartJob,
								Name:   "restartJobRule",
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("JobSet cannot have a failure policy rule with RestartJob or RestartJobAndIgnoreMaxRestarts action and a replicated job with replicas > 1024"),
			),
		},
		{
			name:             "jobset failure policy rule has RestartJobAndIgnoreMaxRestarts action and a replicated job with replicas > 1024",
			enableRestartJob: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1025,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{
								Action: jobset.RestartJobAndIgnoreMaxRestarts,
								Name:   "restartJobAndIgnoreMaxRestartsRule",
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("JobSet cannot have a failure policy rule with RestartJob or RestartJobAndIgnoreMaxRestarts action and a replicated job with replicas > 1024"),
			),
		},
		{
			name:             "jobset failure policy rule has RestartJob action and RestartJob feature gate is disabled",
			enableRestartJob: false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{
								Action: jobset.RestartJob,
								Name:   "restartJobRule",
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("RestartJob and RestartJobAndIgnoreMaxRestarts failure policy actions are not allowed when RestartJob feature gate is disabled"),
			),
		},
		{
			name:             "jobset failure policy rule has RestartJobAndIgnoreMaxRestarts action and RestartJob feature gate is disabled",
			enableRestartJob: false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "rj",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To(int32(1)),
									Parallelism:    ptr.To(int32(1)),
								},
							},
						},
					},
					FailurePolicy: &jobset.FailurePolicy{
						Rules: []jobset.FailurePolicyRule{
							{
								Action: jobset.RestartJobAndIgnoreMaxRestarts,
								Name:   "restartJobAndIgnoreMaxRestartsRule",
							},
						},
					},
					SuccessPolicy: &jobset.SuccessPolicy{},
				},
			},
			want: errors.Join(
				fmt.Errorf("RestartJob and RestartJobAndIgnoreMaxRestarts failure policy actions are not allowed when RestartJob feature gate is disabled"),
			),
		},
	}

	dependsOnTests := []validationTestCase{
		{
			name: "DependsOn is valid since job-2 depends on job-1 and job-3 depends on job-1",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-2",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-3",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(),
		},
		{
			name: "DependsOn is valid since job-2 depends on job-1 and job-3 depends on job-2",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-2",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-3",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-2",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(),
		},
		{
			name: "DependsOn is valid since job-3 depends on job-1 and job-2",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name:      "job-2",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-3",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
								{
									Name:   "job-2",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(),
		},
		{
			name: "DependsOn is invalid since job-2 depends on job-3",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-2",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-3",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-3",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob: job-2 cannot depend on replicatedJob: job-3")),
		},
		{
			name: "DependsOn is invalid since job-2 depends on job-3 and job-1",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-2",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
								{
									Name:   "job-3",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-3",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-1",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob: job-2 cannot depend on replicatedJob: job-3")),
		},
		{
			name: "job-2 depends on invalid ReplicatedJob",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-2",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "invalid",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob: job-2 cannot depend on replicatedJob: invalid")),
		},
		{
			name: "job-2 depends on itself",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
						{
							Name: "job-2",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "job-2",
									Status: "Ready",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob: job-2 cannot depend on replicatedJob: job-2")),
		},
		{
			name: "dependsOn should not fail if there are no replicated jobs",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy:  &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{},
				},
			},
		},
		{
			name: "dependsOn cannot be set for first replicated job",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "job-1",
							DependsOn: []jobset.DependsOn{
								{
									Name:   "invalid",
									Status: "Complete",
								},
							},
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("DependsOn can't be set for the first ReplicatedJob")),
		},
	}

	testPVCSpec := corev1.PersistentVolumeClaimSpec{
		AccessModes: []corev1.PersistentVolumeAccessMode{
			corev1.ReadWriteMany,
		},
		Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse("1Gi"),
			},
		},
	}

	dottedVolumePod := validPodTemplateSpec.DeepCopy()
	dottedVolumePod.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "test.volume", MountPath: "/test/path"}}

	volumeClaimPolicyTests := []validationTestCase{
		{
			name: "volumeClaimPolicy is valid since volume exists in the container",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "test-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(),
		},
		{
			name: "volumeClaimPolicy is valid since volume exists in the initContainer",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
												},
											},
										},
									},
								},
							},
						},
						{
							Name:      "job-2",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											InitContainers: []corev1.Container{
												{
													Name:  "test-init",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "test-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(),
		},
		{
			name: "volumeClaimPolicy is invalid since template names are not unique",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "duplicate-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "duplicate-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyRetain),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "duplicate-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("names must be unique for VolumeClaimPolicies template")),
		},
		{
			name: "volumeClaimPolicy is invalid since template name has uppercase letters",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "InvalidVolumeName",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "InvalidVolumeName",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.New("a lowercase RFC 1123 label must consist of lower case alphanumeric characters"),
		},
		{
			name: "volumeClaimPolicy rejects a dotted template name even with a matching volumeMount",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{{
						Templates: []corev1.PersistentVolumeClaim{{
							ObjectMeta: metav1.ObjectMeta{Name: "test.volume"},
							Spec:       testPVCSpec,
						}},
					}},
					ReplicatedJobs: []jobset.ReplicatedJob{{
						Name:      "job-1",
						GroupName: "default",
						Replicas:  1,
						Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: *dottedVolumePod}},
					}},
				},
			},
			want: errors.New(`Invalid value: "test.volume": must not contain dots`),
		},
		{
			name: "volumeClaimPolicy is invalid since template name is too long",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: strings.Repeat("a", 64),
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      strings.Repeat("a", 64),
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("VolumeClaimPolicies template name is too long")),
		},
		{
			name: "volumeClaimPolicy is invalid since no matching volumeMount in containers",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob containers don't have a matching volumeMount")),
		},
		{
			name: "volumeClaimPolicy is invalid since volume name conflicts with existing volume",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "conflicting-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "conflicting-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
											Volumes: []corev1.Volume{
												{
													Name: "conflicting-volume",
													VolumeSource: corev1.VolumeSource{
														EmptyDir: &corev1.EmptyDirVolumeSource{},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("volume name conflicts with VolumeClaimPolicy template name")),
		},
		{
			name: "volumeClaimPolicy is valid when existing PVC matches template spec",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "js",
					Namespace: "default",
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyRetain),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "test-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			existingObjs: []runtime.Object{
				&corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-volume-js",
						Namespace: "default",
					},
					Spec: testPVCSpec,
				},
			},
			want: errors.Join(),
		},
		{
			name: "volumeClaimPolicy retention policy must be retain for existing PVC",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "js",
					Namespace: "default",
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyDelete),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "test-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			existingObjs: []runtime.Object{
				&corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-volume-js",
						Namespace: "default",
					},
					Spec: testPVCSpec,
				},
			},
			want: errors.Join(fmt.Errorf("retentionPolicy must be retain when PVC exist")),
		},
		{
			name: "volumeClaimPolicy with unset whenDeleted defaults to delete and is rejected for existing PVC",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "js",
					Namespace: "default",
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "test-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			existingObjs: []runtime.Object{
				&corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-volume-js",
						Namespace: "default",
					},
					Spec: testPVCSpec,
				},
			},
			want: errors.Join(fmt.Errorf("retentionPolicy must be retain when PVC exist")),
		},
		{
			name: "volumeClaimPolicy is invalid when existing PVC does not match template spec",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "js",
					Namespace: "default",
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					VolumeClaimPolicies: []jobset.VolumeClaimPolicy{
						{
							Templates: []corev1.PersistentVolumeClaim{
								{
									ObjectMeta: metav1.ObjectMeta{
										Name: "test-volume",
									},
									Spec: testPVCSpec,
								},
							},
							RetentionPolicy: &jobset.VolumeRetentionPolicy{
								WhenDeleted: ptr.To(jobset.RetentionPolicyRetain),
							},
						},
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name:  "test",
													Image: "bash:latest",
													VolumeMounts: []corev1.VolumeMount{
														{
															Name:      "test-volume",
															MountPath: "/test/path",
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			existingObjs: []runtime.Object{
				&corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-volume-js",
						Namespace: "default",
					},
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{
							corev1.ReadWriteOnce,
						},
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("2Gi"),
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec does not match existing PVC")),
		},
	}

	inPlaceRestartTests := []validationTestCase{
		{
			name:                 "InPlaceRestart restart strategy cannot be set when InPlaceRestart feature gate is disabled",
			enableInPlaceRestart: false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("InPlaceRestart restart strategy cannot be set when InPlaceRestart feature gate is disabled")),
		},
		{
			name:                 "InPlaceRestart restart strategy can be set when InPlaceRestart feature gate is enabled",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                 "InPlaceRestart enabled: backoffLimit is not MaxInt32",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](0),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob job-1: must be set to 2147483647 (MaxInt32) when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: podReplacementPolicy is not Failed",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.TerminatingOrFailed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob job-1: must be set to Failed when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: completions != parallelism",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](2),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob job-1: completions and parallelism must be set and equal to each other when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: completions is nil",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob job-1: completions and parallelism must be set and equal to each other when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: parallelism is nil",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob job-1: completions and parallelism must be set and equal to each other when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: dependsOn is set",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "leader",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
						{
							Name:      "follower",
							GroupName: "default",
							Replicas:  1,
							DependsOn: []jobset.DependsOn{{Name: "leader", Status: jobset.DependencyReady}},
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("replicatedJob follower: dependsOn cannot be set when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: startupPolicyOrder is InOrder",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					StartupPolicy: &jobset.StartupPolicy{
						StartupPolicyOrder: jobset.InOrder,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "leader",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("startupPolicyOrder cannot be InOrder when in-place restart is enabled")),
		},
		{
			name:                 "InPlaceRestart enabled: startupPolicyOrder is AnyOrder",
			enableInPlaceRestart: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{},
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					StartupPolicy: &jobset.StartupPolicy{
						StartupPolicyOrder: jobset.AnyOrder,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "leader",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism:          ptr.To[int32](1),
									Completions:          ptr.To[int32](1),
									BackoffLimit:         ptr.To[int32](math.MaxInt32),
									PodReplacementPolicy: ptr.To(batchv1.Failed),
									Template:             validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: nil,
		},
	}

	activeDeadlineSecondsTests := []validationTestCase{
		{
			name:                        "activeDeadlineSeconds cannot be set when JobSetActiveDeadlineSeconds feature gate is disabled",
			enableActiveDeadlineSeconds: false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy:         &jobset.SuccessPolicy{},
					ActiveDeadlineSeconds: ptr.To[int64](60),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: errors.Join(field.Invalid(field.NewPath("spec", "activeDeadlineSeconds"), int64(60), "cannot be set when JobSetActiveDeadlineSeconds feature gate is disabled")),
		},
		{
			name:                        "activeDeadlineSeconds can be set when JobSetActiveDeadlineSeconds feature gate is enabled",
			enableActiveDeadlineSeconds: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy:         &jobset.SuccessPolicy{},
					ActiveDeadlineSeconds: ptr.To[int64](60),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "job-1",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Template: validPodTemplateSpec,
								},
							},
						},
					},
				},
			},
			want: nil,
		},
	}

	schedulingTests := []validationTestCase{
		{
			name:                          "top-level policy combined with replicatedJobs is rejected (JobSetGangOfGangs gate off)",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "workers", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs: Forbidden: cannot be set together with top-level schedulingPolicy, schedulingConstraints, or disruptionMode unless the JobSetGangOfGangs feature gate is enabled")),
		},
		{
			// With JobSetGangOfGangs on, the combination compiles into a composite
			// PodGroup tree: the top-level policy is the root and the untargeted
			// leader falls back to it.
			name:                          "top-level policy combined with replicatedJobs is accepted (JobSetGangOfGangs gate on)",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								SchedulingPolicy:     &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}},
							},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: composite minGroupCount accepted in composite mode",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: Gang root rejected with DependsOn (deadlock)",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, DependsOn: []jobset.DependsOn{{Name: "leader", Status: jobset.DependencyReady}}, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.schedulingPolicy: Forbidden: a full-quorum Gang root cannot be combined with sequenced startup (DependsOn or InOrder) in gang-of-gangs mode: its gang quorum could never be met while a dependent ReplicatedJob's Jobs are deferred. Use a Basic root, or set an explicit schedulingPolicy.gang.minGroupCount to opt into partial quorum")),
		},
		{
			name:                          "gang of gangs: default (constraints-only) root rejected with DependsOn",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, DependsOn: []jobset.DependsOn{{Name: "leader", Status: jobset.DependencyReady}}, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						// No schedulingPolicy: the controller defaults the composite root to
						// Gang, so this is still a full-quorum Gang root and must be rejected.
						DisruptionMode: &schedulingv1alpha3.WorkloadCompositePodGroupDisruptionMode{
							All: &schedulingv1alpha3.WorkloadCompositePodGroupAllDisruptionMode{},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.schedulingPolicy: Forbidden: a full-quorum Gang root cannot be combined with sequenced startup (DependsOn or InOrder) in gang-of-gangs mode: its gang quorum could never be met while a dependent ReplicatedJob's Jobs are deferred. Use a Basic root, or set an explicit schedulingPolicy.gang.minGroupCount to opt into partial quorum")),
		},
		{
			name:                          "gang of gangs: Basic root accepted with DependsOn",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, DependsOn: []jobset.DependsOn{{Name: "leader", Status: jobset.DependencyReady}}, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: Gang root with explicit minGroupCount accepted with DependsOn",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, DependsOn: []jobset.DependsOn{{Name: "leader", Status: jobset.DependencyReady}}, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
						},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: composite minGroupCount rejected with the JobSetGangOfGangs gate off",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "workers", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)}},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.schedulingPolicy.gang.minGroupCount: Forbidden: is only supported with the JobSetGangOfGangs feature gate enabled")),
		},
		{
			name:                          "gang of gangs: root minGroupCount cannot exceed the number of groups",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "workers", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)}},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.schedulingPolicy.gang.minGroupCount: Invalid value: 2: cannot exceed the number of groups under the root CompositePodGroup (1): one per replicatedJobs entry and one per ReplicatedJob no entry targets")),
		},
		{
			name:                          "gang of gangs: entry minGroupCount without job counts targeted ReplicatedJobs",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "driver", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 2, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"driver", "workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: entry minGroupCount without job cannot exceed targeted ReplicatedJobs",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "driver", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 2, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"driver", "workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](3)}}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[0].schedulingPolicy.gang.minGroupCount: Invalid value: 3: cannot exceed the number of targeted ReplicatedJobs (2), one leaf PodGroup each")),
		},
		{
			name:                          "gang of gangs: entry minGroupCount with job cannot exceed replicas",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "workers", GroupName: "default", Replicas: 2, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](3)}}, Job: &jobset.JobScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{}}}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[0].schedulingPolicy.gang.minGroupCount: Invalid value: 3: cannot exceed the number of Jobs (replicas) of replicatedJob \"workers\" (2)")),
		},
		{
			name:                          "gang of gangs: entry-level fields with job accepted with the gate on",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "workers", GroupName: "default", Replicas: 2, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)}}, Job: &jobset.JobScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{}}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: replicatedJobs-only JobSet may leave a ReplicatedJob untargeted",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "driver", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: replicatedJobs-only JobSet gets a Basic root and is accepted with DependsOn",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "leader", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "workers", GroupName: "default", Replicas: 1, DependsOn: []jobset.DependsOn{{Name: "leader", Status: jobset.DependencyReady}}, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"leader"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
							{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "gang of gangs: 8 entries plus an untargeted ReplicatedJob exceed the root's group cap",
			enableWorkloadAwareScheduling: true,
			enableGangOfGangs:             true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{Name: "a", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "b", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "c", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "d", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "e", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "f", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "g", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "h", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
						{Name: "extra", GroupName: "default", Replicas: 1, Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}}},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{}},
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"a"}},
							{TargetReplicatedJobs: []string{"b"}},
							{TargetReplicatedJobs: []string{"c"}},
							{TargetReplicatedJobs: []string{"d"}},
							{TargetReplicatedJobs: []string{"e"}},
							{TargetReplicatedJobs: []string{"f"}},
							{TargetReplicatedJobs: []string{"g"}},
							{TargetReplicatedJobs: []string{"h"}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs: Too many: 9: must have at most 8 items")),
		},
		{
			name:                          "scheduling rejected when feature gate disabled",
			enableWorkloadAwareScheduling: false,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling: Forbidden: cannot be set when JobSetWorkloadAwareSchedulingAPI feature gate is disabled")),
		},
		{
			name:                          "scheduling accepted when feature gate enabled",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "scheduling invalid targetReplicatedJobs",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"nonexistent"}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[0].targetReplicatedJobs[0]: Invalid value: \"nonexistent\": does not reference a valid replicatedJob name")),
		},
		// Note: duplicate targetReplicatedJobs is already enforced by the API server
		// via +listType=map and +listMapKey=targetReplicatedJobs, so no webhook test needed.
		{
			// A ReplicatedJob named "leader-worker" no longer collides with the
			// generated PodGroupTemplate name of a group targeting
			// ["leader","worker"]: every generated name carries a
			// source-identity hash (the group hashes as a ReplicatedJobGroup,
			// the ungrouped ReplicatedJob as a ReplicatedJob), so the shared
			// "leader-worker" prefix is no longer a collision. The only
			// remaining error is that the "leader-worker" ReplicatedJob is not
			// covered by any replicatedJobs entry.
			name:                          "scheduling group name matching a ReplicatedJob name no longer collides (hash disambiguates)",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "leader",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
						{
							Name:      "worker",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
						{
							Name:      "leader-worker",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"leader", "worker"}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs[2].name: Invalid value: \"leader-worker\": must be targeted by a replicatedJobs entry when spec.scheduling does not set a top-level schedulingPolicy, schedulingConstraints, or disruptionMode")),
		},
		{
			name:                          "scheduling requires at least one replicatedJob",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy:  &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs: Invalid value: []: must contain at least one replicatedJob when scheduling is configured")),
		},
		{
			name:                          "replicatedJobs must cover every replicatedJob when no top-level scheduling API is set",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "driver",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"driver"},
								SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
									Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf(`spec.replicatedJobs[1].name: Invalid value: "workers": must be targeted by a replicatedJobs entry when spec.scheduling does not set a top-level schedulingPolicy, schedulingConstraints, or disruptionMode`)),
		},
		{
			name:                          "replicatedJobs covering every replicatedJob with no top-level scheduling API is valid",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "driver",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"driver"},
								SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
									Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
								},
							},
							{
								TargetReplicatedJobs: []string{"workers"},
								SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
									Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
								},
							},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "replicatedJobs cannot target the same replicatedJob across different entries",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}},
							{TargetReplicatedJobs: []string{"workers"}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[1].targetReplicatedJobs[0]: Invalid value: \"workers\": is targeted by more than one replicatedJobs entry")),
		},
		{
			name:                          "replicatedJobs sharing a PodGroup require matching priorityClassName",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "driver",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: corev1.PodTemplateSpec{
								ObjectMeta: validPodTemplateSpec.ObjectMeta,
								Spec: func() corev1.PodSpec {
									s := validPodTemplateSpec.Spec.DeepCopy()
									s.PriorityClassName = "high-priority"
									return *s
								}(),
							}}},
						},
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: corev1.PodTemplateSpec{
								ObjectMeta: validPodTemplateSpec.ObjectMeta,
								Spec: func() corev1.PodSpec {
									s := validPodTemplateSpec.Spec.DeepCopy()
									s.PriorityClassName = "low-priority"
									return *s
								}(),
							}}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"driver", "workers"}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs[1].template.spec.template.spec.priorityClassName: Invalid value: \"low-priority\": must match \"high-priority\": every ReplicatedJob of a JobSet with spec.scheduling compiles into one Workload, whose templates must share one priorityClassName")),
		},
		{
			name:                          "scheduling both basic and gang set",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
							Gang:  &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.schedulingPolicy: Invalid value: \"{basic, gang}\": must specify exactly one of: `basic`, `gang`")),
		},
		{
			name:                          "top-level gang requires matching priority classes",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "driver",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: corev1.PodTemplateSpec{
								ObjectMeta: validPodTemplateSpec.ObjectMeta,
								Spec: func() corev1.PodSpec {
									s := validPodTemplateSpec.Spec.DeepCopy()
									s.PriorityClassName = "high-priority"
									return *s
								}(),
							}}},
						},
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Template: corev1.PodTemplateSpec{
								ObjectMeta: validPodTemplateSpec.ObjectMeta,
								Spec: func() corev1.PodSpec {
									s := validPodTemplateSpec.Spec.DeepCopy()
									s.PriorityClassName = "low-priority"
									return *s
								}(),
							}}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs[1].template.spec.template.spec.priorityClassName: Invalid value: \"low-priority\": must match \"high-priority\": every ReplicatedJob of a JobSet with spec.scheduling compiles into one Workload, whose templates must share one priorityClassName")),
		},
		{
			name:                          "scheduling rejected when replicatedJob template sets schedulingGroup directly",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
								Parallelism: ptr.To[int32](1),
								Template: corev1.PodTemplateSpec{Spec: func() corev1.PodSpec {
									s := validPodTemplateSpec.Spec.DeepCopy()
									s.SchedulingGroup = &corev1.PodSchedulingGroup{PodGroupName: ptr.To("user-set-group")}
									return *s
								}()},
							}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs[0].template.spec.template.spec.schedulingGroup: Forbidden: cannot be set directly when spec.scheduling is configured; the JobSet controller manages this field")),
		},
		{
			name:                          "scheduling rejected when replicatedJob template sets its own spec.scheduling",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
								Parallelism: ptr.To[int32](1),
								Scheduling:  &batchv1.JobSchedulingConfiguration{},
								Template:    validPodTemplateSpec,
							}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](1)},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs[0].template.spec.scheduling: Forbidden: cannot be set when spec.scheduling is configured; use spec.scheduling instead")),
		},
		{
			name:                          "scheduling nil is valid (no-op)",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "job targeting exactly one replicatedJob is valid",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								Job: &jobset.JobScheduling{
									DisruptionMode: &schedulingv1alpha3.WorkloadPodGroupDisruptionMode{All: &schedulingv1alpha3.WorkloadPodGroupAllDisruptionMode{}},
								},
							},
						},
					},
				},
			},
			want: nil,
		},
		{
			name:                          "job requires exactly one targetReplicatedJobs",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "driver",
							GroupName: "default",
							Replicas:  1,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](1), Template: validPodTemplateSpec}},
						},
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"driver", "workers"},
								Job:                  &jobset.JobScheduling{},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf(`spec.scheduling.replicatedJobs[0].targetReplicatedJobs: Invalid value: ["driver","workers"]: must target exactly one replicatedJob when job is set`)),
		},
		{
			name:                          "job cannot be combined with leaf-level schedulingPolicy",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
									Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
								},
								Job: &jobset.JobScheduling{},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[0].job: Invalid value: true: cannot be set together with schedulingPolicy, schedulingConstraints, or disruptionMode on the same replicatedJobs entry")),
		},
		{
			name:                          "job gang minCount cannot exceed the Job's own parallelism",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								Job: &jobset.JobScheduling{
									SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{
										Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{MinCount: ptr.To[int32](5)},
									},
								},
							},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[0].job.schedulingPolicy.gang.minCount: Invalid value: 5: cannot exceed the per-Job pod count (parallelism) of replicatedJob \"workers\" (2)")),
		},
		{
			name:                          "exclusive-topology on the JobSet is rejected with spec.scheduling",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](4), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{},
				},
			},
			want: errors.Join(fmt.Errorf("metadata.annotations[alpha.jobset.sigs.k8s.io/exclusive-topology]: Forbidden: %s", exclusivePlacementWithSchedulingErrMsg)),
		},
		{
			name:                          "exclusive-topology on a replicatedJob template is rejected with spec.scheduling",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template: batchv1.JobTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{jobset.ExclusiveKey: "rack"}},
								Spec:       batchv1.JobSpec{Parallelism: ptr.To[int32](4), Template: validPodTemplateSpec},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"workers"}, Job: &jobset.JobScheduling{}},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("spec.replicatedJobs[0].template.metadata.annotations[alpha.jobset.sigs.k8s.io/exclusive-topology]: Forbidden: %s", exclusivePlacementWithSchedulingErrMsg)),
		},
		{
			name:                          "exclusive-topology with the node-selector strategy is rejected with spec.scheduling",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: "js",
					Annotations: map[string]string{
						jobset.ExclusiveKey:            "rack",
						jobset.NodeSelectorStrategyKey: "true",
					},
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](4), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{},
				},
			},
			want: errors.Join(fmt.Errorf("metadata.annotations[alpha.jobset.sigs.k8s.io/exclusive-topology]: Forbidden: %s", exclusivePlacementWithSchedulingErrMsg)),
		},
		{
			name:                          "exclusive-topology is rejected with top-level basic scheduling",
			enableWorkloadAwareScheduling: true,
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					SuccessPolicy: &jobset.SuccessPolicy{Operator: jobset.OperatorAll},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:      "workers",
							GroupName: "default",
							Replicas:  2,
							Template:  batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](4), Template: validPodTemplateSpec}},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
						},
					},
				},
			},
			want: errors.Join(fmt.Errorf("metadata.annotations[alpha.jobset.sigs.k8s.io/exclusive-topology]: Forbidden: %s", exclusivePlacementWithSchedulingErrMsg)),
		},
	}

	testGroups := [][]validationTestCase{
		uncategorizedTests,
		jobsetControllerNameTests,
		failurePolicyTests,
		dependsOnTests,
		volumeClaimPolicyTests,
		inPlaceRestartTests,
		activeDeadlineSecondsTests,
		schedulingTests,
	}
	var testCases []validationTestCase
	for _, testGroup := range testGroups {
		testCases = append(testCases, testGroup...)
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Create a new client with existing objects if provided
			testClient := fake.NewFakeClient(tc.existingObjs...)
			testWebhook := &jobSetWebhook{client: testClient}
			features.SetFeatureGateDuringTest(t, features.InPlaceRestart, tc.enableInPlaceRestart)
			features.SetFeatureGateDuringTest(t, features.RestartJob, tc.enableRestartJob)
			features.SetFeatureGateDuringTest(t, features.JobSetActiveDeadlineSeconds, tc.enableActiveDeadlineSeconds)
			features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, tc.enableWorkloadAwareScheduling)
			features.SetFeatureGateDuringTest(t, features.JobSetGangOfGangs, tc.enableGangOfGangs)
			_, err := testWebhook.ValidateCreate(context.TODO(), tc.js.DeepCopy())
			if err != nil && tc.want != nil {
				// Verify it's specifically a 422 StatusError
				var statusErr *apierrors.StatusError
				require.ErrorAs(t, err, &statusErr, "expected *apierrors.StatusError")
				assert.Equal(t, int32(422), statusErr.ErrStatus.Code)
				assert.Equal(t, metav1.StatusReasonInvalid, statusErr.ErrStatus.Reason)

				// Verify all expected error substrings are present
				for _, wantErr := range strings.Split(tc.want.Error(), "\n") {
					assert.Contains(t, err.Error(), wantErr)
				}
			} else if err != nil && tc.want == nil {
				t.Errorf("unexpected error: %v", err)
			} else if err == nil && tc.want != nil {
				t.Errorf("missing expected error: %v", tc.want)
			}
		})
	}
}

func TestGetJobSetNameForValidation(t *testing.T) {
	t.Parallel()

	t.Run("name is used directly", func(t *testing.T) {
		got := getJobSetNameForValidation(&jobset.JobSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "jobset-name",
			},
		})

		assert.Equal(t, "jobset-name", got)
	})

	t.Run("generateName uses apiserver truncation rules", func(t *testing.T) {
		got := getJobSetNameForValidation(&jobset.JobSet{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: strings.Repeat("a", 60),
			},
		})

		assert.Len(t, got, 63)
		assert.True(t, strings.HasPrefix(got, strings.Repeat("a", 58)))
	})

	t.Run("empty metadata returns empty name", func(t *testing.T) {
		got := getJobSetNameForValidation(&jobset.JobSet{})
		assert.Empty(t, got)
	})
}

func TestValidateUpdateContainerResources(t *testing.T) {
	tests := []struct {
		name       string
		enableGate bool
		suspended  bool
		mutate     func(*corev1.Container, *corev1.PodSpec)
		wantError  bool
	}{
		{
			name: "requests and limits are mutable", enableGate: true, suspended: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) {
				c.Resources.Requests[corev1.ResourceCPU] = resource.MustParse("2")
				c.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("4")
			},
		},
		{
			name: "claim references are mutable", enableGate: true, suspended: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) {
				c.Resources.Claims = []corev1.ResourceClaim{{Name: "second"}}
			},
		},
		{
			name: "claim references can be removed", enableGate: true, suspended: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) { c.Resources.Claims = nil },
		},
		{
			name: "claim references are immutable with gate disabled", suspended: true, wantError: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) {
				c.Resources.Claims = []corev1.ResourceClaim{{Name: "second"}}
			},
		},
		{
			name: "requests are immutable with gate disabled", suspended: true, wantError: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) {
				c.Resources.Requests[corev1.ResourceCPU] = resource.MustParse("2")
			},
		},
		{
			name: "resources are immutable while running", enableGate: true, wantError: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) {
				c.Resources.Requests[corev1.ResourceCPU] = resource.MustParse("2")
			},
		},
		{
			name: "claim references are immutable while running", enableGate: true, wantError: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) {
				c.Resources.Claims = []corev1.ResourceClaim{{Name: "second"}}
			},
		},
		{
			name: "image remains immutable", enableGate: true, suspended: true, wantError: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) { c.Image = "other:latest" },
		},
		{
			name: "command remains immutable", enableGate: true, suspended: true, wantError: true,
			mutate: func(c *corev1.Container, _ *corev1.PodSpec) { c.Command = []string{"other"} },
		},
		{
			name: "pod resource claim definitions remain immutable", enableGate: true, suspended: true, wantError: true,
			mutate: func(_ *corev1.Container, pod *corev1.PodSpec) {
				pod.ResourceClaims[0].ResourceClaimName = ptr.To("replacement")
			},
		},
	}
	for _, containerType := range []string{"container", "initContainer"} {
		for _, tc := range tests {
			t.Run(containerType+"/"+tc.name, func(t *testing.T) {
				features.SetFeatureGateDuringTest(t, features.MutablePodResourcesForSuspendedJobSets, tc.enableGate)
				old := &jobset.JobSet{
					ObjectMeta: metav1.ObjectMeta{Name: "js"},
					Spec: jobset.JobSetSpec{
						Suspend:        ptr.To(tc.suspended),
						ReplicatedJobs: []jobset.ReplicatedJob{{Name: "rjob", Replicas: 1}},
					},
				}
				pod := &old.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec
				*pod = *TestPodTemplate.Spec.DeepCopy()
				pod.ResourceClaims = []corev1.PodResourceClaim{
					{Name: "first", ResourceClaimName: ptr.To("first-claim")},
					{Name: "second", ResourceClaimName: ptr.To("second-claim")},
				}
				container := &pod.Containers[0]
				if containerType == "initContainer" {
					pod.InitContainers = []corev1.Container{{Name: "init", Image: "busybox:latest"}}
					container = &pod.InitContainers[0]
				}
				container.Resources = corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
					Claims:   []corev1.ResourceClaim{{Name: "first"}},
				}
				updated := old.DeepCopy()
				updatedPod := &updated.Spec.ReplicatedJobs[0].Template.Spec.Template.Spec
				updatedContainer := &updatedPod.Containers[0]
				if containerType == "initContainer" {
					updatedContainer = &updatedPod.InitContainers[0]
				}
				tc.mutate(updatedContainer, updatedPod)
				webhook := &jobSetWebhook{client: fake.NewFakeClient()}
				_, err := webhook.ValidateUpdate(context.Background(), old, updated)
				if tc.wantError {
					require.True(t, apierrors.IsInvalid(err), "expected invalid update, got %v", err)
				} else {
					require.NoError(t, err)
				}
			})
		}
	}
}

// elasticCoordinatorReplicatedJobs returns an Indexed ReplicatedJob named
// "workers" with the given parallelism and completions.
func elasticCoordinatorReplicatedJobs(completions int32) []jobset.ReplicatedJob {
	return []jobset.ReplicatedJob{{
		Name:     "workers",
		Replicas: 1,
		Template: batchv1.JobTemplateSpec{
			Spec: batchv1.JobSpec{
				CompletionMode: ptr.To(batchv1.IndexedCompletion),
				Parallelism:    ptr.To(completions),
				Completions:    ptr.To(completions),
			},
		},
	}}
}

func TestValidateUpdate(t *testing.T) {
	validObjectMeta := metav1.ObjectMeta{
		Name: "js",
	}
	validReplicatedJobs := []jobset.ReplicatedJob{
		{
			Name:     "test-jobset-replicated-job-0",
			Replicas: 1,
			Template: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Parallelism: ptr.To[int32](1),
				},
			},
		},
		{
			Name:     "test-jobset-replicated-job-1",
			Replicas: 1,
			Template: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Parallelism: ptr.To[int32](1),
				},
			},
		},
	}
	// elasticCoordinatorJobSet returns a JobSet whose coordinator is the given pod of a single Indexed Job with the given size.
	elasticCoordinatorJobSet := func(size int32, podIndex int) *jobset.JobSet {
		return &jobset.JobSet{
			ObjectMeta: validObjectMeta,
			Spec: jobset.JobSetSpec{
				Coordinator: &jobset.Coordinator{
					ReplicatedJob: "test-jobset-replicated-job-0",
					JobIndex:      0,
					PodIndex:      podIndex,
				},
				ReplicatedJobs: []jobset.ReplicatedJob{
					{
						Name:     "test-jobset-replicated-job-0",
						Replicas: 1,
						Template: batchv1.JobTemplateSpec{
							Spec: batchv1.JobSpec{
								CompletionMode: ptr.To(batchv1.IndexedCompletion),
								Parallelism:    ptr.To(size),
								Completions:    ptr.To(size),
							},
						},
					},
				},
			},
		}
	}
	// A ReplicatedJob name that fits every generated Job and Pod name, but makes
	// the coordinator label value exceed 63 characters with coordinatorNetwork.
	longCoordinatorRJobName := strings.Repeat("w", 28)
	coordinatorNetwork := &jobset.Network{Subdomain: strings.Repeat("s", 30)}
	coordinatorReplicatedJobs := []jobset.ReplicatedJob{
		{
			Name:     "leader",
			Replicas: 2,
			Template: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					CompletionMode: ptr.To(batchv1.IndexedCompletion),
					Parallelism:    ptr.To[int32](2),
					Completions:    ptr.To[int32](2),
				},
			},
		},
		{
			Name:     longCoordinatorRJobName,
			Replicas: 1,
			Template: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					CompletionMode: ptr.To(batchv1.IndexedCompletion),
					Parallelism:    ptr.To[int32](1),
					Completions:    ptr.To[int32](1),
				},
			},
		},
	}
	testCases := []struct {
		name                            string
		oldJs                           *jobset.JobSet
		js                              *jobset.JobSet
		want                            error
		enableElasticJobSet             bool
		enableActiveDeadlineSeconds     bool
		enableSchedulingAPI             bool
		enableSuspendedResourceMutation bool
	}{
		{
			name: "update suspend",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
				},
			},
		},
		{
			name: "coordinator updated to a valid pod",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "leader", JobIndex: 0, PodIndex: 0},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "leader", JobIndex: 1, PodIndex: 1},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
		},
		{
			name: "coordinator updated to a replicated job that does not exist",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "leader", JobIndex: 0, PodIndex: 0},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "fake-rjob", JobIndex: 0, PodIndex: 0},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			want: errors.Join(fmt.Errorf("spec.coordinator: Invalid value: coordinator replicatedJob fake-rjob does not exist")),
		},
		{
			name: "coordinator set on update with an out of range pod index",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "leader", JobIndex: 0, PodIndex: 2},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			want: errors.Join(fmt.Errorf("spec.coordinator: Invalid value: coordinator pod index 2 is invalid for replicatedJob leader job index 0")),
		},
		{
			name: "coordinator updated to a label value that is too long",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "leader", JobIndex: 0, PodIndex: 0},
					Network:        coordinatorNetwork,
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: longCoordinatorRJobName, JobIndex: 0, PodIndex: 0},
					Network:        coordinatorNetwork,
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			want: errors.Join(fmt.Errorf("spec.coordinator: Invalid value: must be no more than 63 bytes")),
		},
		{
			name: "unchanged coordinator is not re-validated",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "fake-rjob"},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{Name: "js", Labels: map[string]string{"hello": "world"}},
				Spec: jobset.JobSetSpec{
					Coordinator:    &jobset.Coordinator{ReplicatedJob: "fake-rjob"},
					ReplicatedJobs: coordinatorReplicatedJobs,
				},
			},
		},
		{
			name: "update labels",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{Name: "js", Labels: map[string]string{"hello": "world"}},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
				},
			},
		},
		{
			name: "managedBy is immutable",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ManagedBy:      ptr.To("example.com/new"),
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ManagedBy:      ptr.To("example.com/old"),
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("managedBy"), ptr.To("example.com/new"), "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "scheduling is immutable",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("scheduling"), "", "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "scheduling is immutable even when unset on the old object",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("scheduling"), "", "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "scheduling can be updated while JobSet is suspended",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
				Status: jobset.JobSetStatus{Conditions: []metav1.Condition{{
					Type:   string(jobset.JobSetSuspended),
					Status: metav1.ConditionTrue,
				}}},
			},
			enableSchedulingAPI: true,
		},
		{
			// Clearing spec.scheduling while suspended would orphan the Jobs: the
			// controller deletes the scheduling objects but only recreates stale
			// Jobs when scheduling is still set, so removal is forbidden.
			name: "scheduling cannot be removed while suspended",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
				Status: jobset.JobSetStatus{Conditions: []metav1.Condition{{
					Type:   string(jobset.JobSetSuspended),
					Status: metav1.ConditionTrue,
				}}},
			},
			enableSchedulingAPI: true,
			want: field.ErrorList{field.Forbidden(
				field.NewPath("spec").Child("scheduling"),
				"cannot be removed once set",
			)}.ToAggregate(),
		},
		{
			// A suspended JobSet may replace spec.scheduling, so the webhook-only
			// create-time scheduling invariants have to be re-checked on update.
			// Without that, suspend -> patch -> resume is a way around them.
			// (Invariants enforced by CEL are re-validated by the API server on
			// every update.)
			name: "scheduling updated while suspended is rejected when it violates a create-time invariant",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{TargetReplicatedJobs: []string{"test-jobset-replicated-job-0"}},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
				Status: jobset.JobSetStatus{Conditions: []metav1.Condition{{
					Type:   string(jobset.JobSetSuspended),
					Status: metav1.ConditionTrue,
				}}},
			},
			enableSchedulingAPI: true,
			want: field.ErrorList{field.Invalid(
				field.NewPath("spec", "replicatedJobs").Index(1).Child("name"),
				"test-jobset-replicated-job-1",
				"must be targeted by a replicatedJobs entry when spec.scheduling does not set a top-level schedulingPolicy, schedulingConstraints, or disruptionMode",
			)}.ToAggregate(),
		},
		{
			name: "scheduling updated while suspended is rejected when the feature gate is disabled",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
				Status: jobset.JobSetStatus{Conditions: []metav1.Condition{{
					Type:   string(jobset.JobSetSuspended),
					Status: metav1.ConditionTrue,
				}}},
			},
			want: field.ErrorList{field.Forbidden(
				field.NewPath("spec", "scheduling"),
				"cannot be set when JobSetWorkloadAwareSchedulingAPI feature gate is disabled",
			)}.ToAggregate(),
		},
		{
			name: "scheduling remains immutable until the suspended condition is set",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{}}},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)}}},
				},
			},
			want: field.ErrorList{field.Invalid(field.NewPath("spec").Child("scheduling"), "", "field is immutable")}.ToAggregate(),
		},
		{
			name: "scheduling cannot be updated while JobSet is being resumed",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{}}},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)}}},
				},
				Status: jobset.JobSetStatus{Conditions: []metav1.Condition{{
					Type:   string(jobset.JobSetSuspended),
					Status: metav1.ConditionTrue,
				}}},
			},
			want: field.ErrorList{field.Invalid(field.NewPath("spec").Child("scheduling"), "", "field is immutable")}.ToAggregate(),
		},
		{
			name: "adding exclusive-topology to a JobSet with spec.scheduling is rejected",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			enableSchedulingAPI: true,
			want: field.ErrorList{field.Forbidden(
				field.NewPath("metadata", "annotations").Key(jobset.ExclusiveKey),
				exclusivePlacementWithSchedulingErrMsg,
			)}.ToAggregate(),
		},
		{
			name: "setting spec.scheduling while suspended is rejected with exclusive-topology",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
				},
				Status: jobset.JobSetStatus{Conditions: []metav1.Condition{{
					Type:   string(jobset.JobSetSuspended),
					Status: metav1.ConditionTrue,
				}}},
			},
			enableSchedulingAPI: true,
			want: field.ErrorList{field.Forbidden(
				field.NewPath("metadata", "annotations").Key(jobset.ExclusiveKey),
				exclusivePlacementWithSchedulingErrMsg,
			)}.ToAggregate(),
		},
		{
			// A JobSet admitted before the combination was rejected must stay
			// updatable, for example so it can be suspended.
			name: "JobSet that already combines exclusive-topology with spec.scheduling can still be updated",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			enableSchedulingAPI: true,
		},
		{
			// Keeping an annotation the JobSet already had does not allow adding
			// another one.
			name: "adding exclusive-topology to a pod template of a JobSet that already has it is rejected",
			js: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: func() []jobset.ReplicatedJob {
						rjobs := []jobset.ReplicatedJob{*validReplicatedJobs[0].DeepCopy(), *validReplicatedJobs[1].DeepCopy()}
						rjobs[1].Template.Spec.Template.Annotations = map[string]string{jobset.ExclusiveKey: "rack"}
						return rjobs
					}(),
					Scheduling: &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "js",
					Annotations: map[string]string{jobset.ExclusiveKey: "rack"},
				},
				Spec: jobset.JobSetSpec{
					Suspend:        ptr.To(true),
					ReplicatedJobs: validReplicatedJobs,
					Scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{}}},
				},
			},
			enableSchedulingAPI: true,
			want: field.ErrorList{field.Forbidden(
				field.NewPath("spec", "replicatedJobs").Index(1).Child("template", "spec", "template", "metadata", "annotations").Key(jobset.ExclusiveKey),
				exclusivePlacementWithSchedulingErrMsg,
			)}.ToAggregate(),
		},
		{
			name: "replicated job pod template can be updated for suspended jobset",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								// Adding an annotation.
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										ObjectMeta: metav1.ObjectMeta{
											Annotations: map[string]string{"key": "value"},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
		},
		{
			name: "replicated job pod template can be updated for jobset getting suspended",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								// Adding an annotation.
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										ObjectMeta: metav1.ObjectMeta{
											Annotations: map[string]string{"key": "value"},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(false),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
		},
		{
			name: "replicated job pod template cannot be updated for running jobset",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								// Adding an annotation.
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										ObjectMeta: metav1.ObjectMeta{
											Annotations: map[string]string{"key": "value"},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "schedulingGates for pod template can be updated for suspended JobSet",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											// Adding a scheduling gate
											SchedulingGates: []corev1.PodSchedulingGate{
												{
													Name: "example.com/gate",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
		},
		{
			name: "schedulingGates for pod template cannot be updated for unsuspended JobSet",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											// Adding a scheduling gate
											SchedulingGates: []corev1.PodSchedulingGate{
												{
													Name: "example.com/gate",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "container resource requests/limits can be updated for suspended JobSet",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													// Updated resource requests/limits.
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("2"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("1"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			enableSuspendedResourceMutation: true,
		},
		{
			name: "container resource requests/limits cannot be updated for suspended JobSet when feature gate is disabled",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													// Updated resource requests/limits.
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("2"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("1"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			// enableSuspendedResourceMutation intentionally left false (default) to verify the
			// mutation is rejected when the feature gate is disabled.
		},
		{
			name: "container resource requests/limits cannot be updated for running JobSet",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													// Updated resource requests/limits.
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("2"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("1"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			enableSuspendedResourceMutation: true,
		},
		{
			name: "container resource claim references can be updated for suspended JobSet when feature gate is enabled",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("1"),
														},
														// Select a different claim without mutating the claim itself.
														Claims: []corev1.ResourceClaim{
															{Name: "new-claim"},
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("1"),
														},
														Claims: []corev1.ResourceClaim{
															{Name: "original-claim"},
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			enableSuspendedResourceMutation: true,
		},
		{
			name: "adding a container while mutating resources for suspended JobSet is not allowed",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("2"),
														},
													},
												},
												{
													Name: "new-sidecar",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Template: corev1.PodTemplateSpec{
										Spec: corev1.PodSpec{
											Containers: []corev1.Container{
												{
													Name: "c",
													Resources: corev1.ResourceRequirements{
														Requests: corev1.ResourceList{
															corev1.ResourceCPU: resource.MustParse("1"),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			enableSuspendedResourceMutation: true,
		},
		{
			name: "replicated job name cannot be updated",
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "new-replicated-job-name",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "valid scaling of parallelism and completions",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](8),
									Completions:    ptr.To[int32](8),
								},
							},
						},
					},
				},
			},
			enableElasticJobSet: true,
		},
		{
			name:  "invalid scaling of completions down to the coordinator pod index",
			oldJs: elasticCoordinatorJobSet(4, 2),
			js:    elasticCoordinatorJobSet(2, 2),
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "coordinator"), jobset.Coordinator{ReplicatedJob: "test-jobset-replicated-job-0", PodIndex: 2}, "coordinator pod index 2 is invalid for replicatedJob test-jobset-replicated-job-0 job index 0"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "invalid scaling of parallelism makes replicas * parallelism exceed MaxInt32",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 30000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 30000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](100000),
									Completions:    ptr.To[int32](100000),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec", "parallelism"), int32(100000), fmt.Sprintf("the product of replicas and parallelism must not exceed %d for replicatedJob 'test-jobset-replicated-job-0'", math.MaxInt32)),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "valid partial scale down of a ReplicatedJob that is already over MaxInt32",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 30000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](100000),
									Completions:    ptr.To[int32](100000),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 30000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](90000),
									Completions:    ptr.To[int32](90000),
								},
							},
						},
					},
				},
			},
			enableElasticJobSet: true,
		},
		{
			name:                "valid scaling of completions that keeps the coordinator pod",
			oldJs:               elasticCoordinatorJobSet(4, 1),
			js:                  elasticCoordinatorJobSet(2, 1),
			enableElasticJobSet: true,
		},
		{
			name: "invalid scaling makes the top-level gang pod count exceed MaxInt32",
			// Each ReplicatedJob stays below MaxInt32 (20000 * 60000), but their sum does not.
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "rjob-a",
							Replicas: 20000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
						{
							Name:     "rjob-b",
							Replicas: 20000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "rjob-a",
							Replicas: 20000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](60000),
									Completions:    ptr.To[int32](60000),
								},
							},
						},
						{
							Name:     "rjob-b",
							Replicas: 20000,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](60000),
									Completions:    ptr.To[int32](60000),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "replicatedJobs"), int64(2400000000), fmt.Sprintf("the total represented pod count across all replicatedJobs must not exceed %d when top-level gang scheduling is used", math.MaxInt32)),
			}.ToAggregate(),
			enableElasticJobSet: true,
			enableSchedulingAPI: true,
		},
		{
			name: "invalid scaling of parallelism to < 1",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](0),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec", "parallelism"), int32(0), "parallelism must be >= 1"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "invalid scaling of completions to < 1",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To[int32](0),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec", "completions"), int32(0), "completions must be >= 1"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "cannot scale parallelism if JobSet is Completed",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
								},
							},
						},
					},
				},
				Status: jobset.JobSetStatus{
					Conditions: []metav1.Condition{
						{
							Type:   string(jobset.JobSetCompleted),
							Status: metav1.ConditionTrue,
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Forbidden(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec"), "Cannot mutate parallelism or completions when JobSet is in a terminal state (Completed or Failed)"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "cannot scale completions if JobSet is Failed",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
				Status: jobset.JobSetStatus{
					Conditions: []metav1.Condition{
						{
							Type:   string(jobset.JobSetFailed),
							Status: metav1.ConditionTrue,
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name: "test-jobset-replicated-job-0",
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Forbidden(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec"), "Cannot mutate parallelism or completions when JobSet is in a terminal state (Completed or Failed)"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "immutability still enforced for other fields during valid scale",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2, // immutable field modified
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4), // Valid scale operation
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "invalid scaling of parallelism and completions when feature gate is disabled",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](2),
									Completions: ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									Parallelism: ptr.To[int32](8),
									Completions: ptr.To[int32](8),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			enableElasticJobSet: false, // Feature gate disabled
		},
		{
			name: "invalid scaling: parallelism and completions must be equal",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 2,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
									Completions:    ptr.To[int32](5), // mismatch
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec", "completions"), int32(5), "completions must be equal to parallelism for Elastic Indexed Jobs"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "adding a new ReplicatedJob while suspended does not panic and is rejected",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "job-a",
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2)}},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "job-a",
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2)}},
						},
						{
							Name:     "job-b", // New job added
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2)}},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
		},
		{
			name: "reordering ReplicatedJobs evaluates ElasticJobSet scaling correctly by name",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "job-a",
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Completions: ptr.To[int32](2)}},
						},
						{
							Name:     "job-b",
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Completions: ptr.To[int32](2)}},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "job-b", // Swapped order
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](2), Completions: ptr.To[int32](2)}},
						},
						{
							Name:     "job-a",
							Template: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Parallelism: ptr.To[int32](4), Completions: ptr.To[int32](4)}}, // Valid scaling operation
						},
					},
				},
			},
			want: field.ErrorList{
				// We do not expect elastic scaling errors (e.g. parallelism mismatch)
				// proving that the webhook correctly mapped Job A to Job A and Job B to Job B.
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "invalid scaling: immutability enforced for NonIndexed jobs even when ElasticJobSet is enabled",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "test-jobset-replicated-job-0",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.NonIndexedCompletion),
									Parallelism:    ptr.To[int32](4), // Attempting to scale a NonIndexed job
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				// Because it's NonIndexed, the webhook doesn't mask the fields,
				// so the standard immutability check catches it.
				field.Invalid(field.NewPath("spec").Child("replicatedJobs"), "", "field is immutable"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name:                        "activeDeadlineSeconds cannot be set on update when JobSetActiveDeadlineSeconds feature gate is disabled",
			enableActiveDeadlineSeconds: false,
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs:        validReplicatedJobs,
					ActiveDeadlineSeconds: ptr.To[int64](60),
				},
			},
			want: field.ErrorList{
				field.Invalid(field.NewPath("spec", "activeDeadlineSeconds"), int64(60), "cannot be set when JobSetActiveDeadlineSeconds feature gate is disabled"),
			}.ToAggregate(),
		},
		{
			name:                        "activeDeadlineSeconds can be set on update when JobSetActiveDeadlineSeconds feature gate is enabled",
			enableActiveDeadlineSeconds: true,
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: validReplicatedJobs,
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs:        validReplicatedJobs,
					ActiveDeadlineSeconds: ptr.To[int64](60),
				},
			},
			want: nil,
		},
		{
			name:                        "unchanged activeDeadlineSeconds does not block other updates when gate is disabled",
			enableActiveDeadlineSeconds: false,
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs:        validReplicatedJobs,
					ActiveDeadlineSeconds: ptr.To[int64](60),
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs:        validReplicatedJobs,
					ActiveDeadlineSeconds: ptr.To[int64](60),
					Suspend:               ptr.To(true),
				},
			},
			want: nil,
		},
		{
			name: "valid downscale ignores composite minGroupCount for pod count",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](4)},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](4)},
						},
					},
				},
			},
			want:                nil,
			enableElasticJobSet: true,
		},
		{
			name: "invalid downscale below configured per-Job Gang minCount",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								Job: &jobset.JobScheduling{
									SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{
										Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{MinCount: ptr.To[int32](3)},
									},
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						ReplicatedJobs: []jobset.ReplicatedJobScheduling{
							{
								TargetReplicatedJobs: []string{"workers"},
								Job: &jobset.JobScheduling{
									SchedulingPolicy: &schedulingv1alpha3.WorkloadPodGroupSchedulingPolicy{
										Gang: &schedulingv1alpha3.WorkloadPodGroupGangSchedulingPolicy{MinCount: ptr.To[int32](3)},
									},
								},
							},
						},
					},
				},
			},
			want:                errors.Join(fmt.Errorf("spec.scheduling.replicatedJobs[0].job.schedulingPolicy.gang.minCount: Invalid value: 3: cannot exceed the per-Job pod count (parallelism) of replicatedJob \"workers\" (2)")),
			enableElasticJobSet: true,
			enableSchedulingAPI: true,
		},
		{
			name: "valid downscale that stays within configured top-level Gang minCount",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](3),
									Completions:    ptr.To[int32](3),
								},
							},
						},
					},
					Scheduling: &jobset.JobSetScheduling{
						SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
							Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{MinGroupCount: ptr.To[int32](2)},
						},
					},
				},
			},
			enableElasticJobSet: true,
		},
		{
			name: "cannot scale down when InPlaceRestart is enabled",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Forbidden(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec"), "Cannot mutate parallelism or completions when in-place restart is enabled"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "cannot scale up when InPlaceRestart is enabled",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](4),
									Completions:    ptr.To[int32](4),
								},
							},
						},
					},
				},
			},
			want: field.ErrorList{
				field.Forbidden(field.NewPath("spec", "replicatedJobs").Index(0).Child("template", "spec"), "Cannot mutate parallelism or completions when in-place restart is enabled"),
			}.ToAggregate(),
			enableElasticJobSet: true,
		},
		{
			name: "non-scaling suspend update allowed when InPlaceRestart is enabled",
			oldJs: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			js: &jobset.JobSet{
				ObjectMeta: validObjectMeta,
				Spec: jobset.JobSetSpec{
					Suspend: ptr.To(true),
					FailurePolicy: &jobset.FailurePolicy{
						RestartStrategy: jobset.InPlaceRestart,
					},
					ReplicatedJobs: []jobset.ReplicatedJob{
						{
							Name:     "workers",
							Replicas: 1,
							Template: batchv1.JobTemplateSpec{
								Spec: batchv1.JobSpec{
									CompletionMode: ptr.To(batchv1.IndexedCompletion),
									Parallelism:    ptr.To[int32](2),
									Completions:    ptr.To[int32](2),
								},
							},
						},
					},
				},
			},
			want:                nil,
			enableElasticJobSet: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := fake.NewFakeClient()
			webhook := &jobSetWebhook{client: fakeClient}
			features.SetFeatureGateDuringTest(t, features.ElasticJobSet, tc.enableElasticJobSet)
			features.SetFeatureGateDuringTest(t, features.JobSetActiveDeadlineSeconds, tc.enableActiveDeadlineSeconds)
			features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, tc.enableSchedulingAPI)
			features.SetFeatureGateDuringTest(t, features.MutablePodResourcesForSuspendedJobSets, tc.enableSuspendedResourceMutation)
			newObj := tc.js.DeepCopy()
			oldObj := tc.oldJs.DeepCopy()
			_, err := webhook.ValidateUpdate(context.TODO(), oldObj, newObj)
			if err != nil && tc.want != nil {
				var statusErr *apierrors.StatusError
				require.ErrorAs(t, err, &statusErr, "expected *apierrors.StatusError")
				assert.Equal(t, int32(422), statusErr.ErrStatus.Code)
				assert.Equal(t, metav1.StatusReasonInvalid, statusErr.ErrStatus.Reason)

				for _, cause := range statusErr.ErrStatus.Details.Causes {
					assert.Contains(t, tc.want.Error(), cause.Field)
					parts := strings.Split(cause.Message, ": ")
					coreReason := parts[len(parts)-1]
					assert.Contains(t, tc.want.Error(), coreReason)
				}
			} else if err != nil && tc.want == nil {
				t.Errorf("unexpected error: %v", err)
			} else if err == nil && tc.want != nil {
				t.Errorf("missing expected error: %v", tc.want)
			}
		})
	}
}

func TestValidateExclusivePlacementWithScheduling(t *testing.T) {
	basic := &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{Basic: &schedulingv1alpha3.WorkloadCompositePodGroupBasicSchedulingPolicy{}}
	exclusive := map[string]string{jobset.ExclusiveKey: "rack"}
	exclusiveWithNodeSelector := map[string]string{jobset.ExclusiveKey: "rack", jobset.NodeSelectorStrategyKey: "true"}
	rjob := func(name string, jobAnnotations, podAnnotations map[string]string) jobset.ReplicatedJob {
		return jobset.ReplicatedJob{
			Name:     name,
			Replicas: 2,
			Template: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Annotations: jobAnnotations},
				Spec: batchv1.JobSpec{
					Parallelism: ptr.To[int32](4),
					Template:    corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: podAnnotations}},
				},
			},
		}
	}
	jobSetPath := field.NewPath("metadata", "annotations").Key(jobset.ExclusiveKey)
	rjobPath := func(i int) *field.Path {
		return field.NewPath("spec", "replicatedJobs").Index(i).Child("template", "metadata", "annotations").Key(jobset.ExclusiveKey)
	}
	podPath := func(i int) *field.Path {
		return field.NewPath("spec", "replicatedJobs").Index(i).Child("template", "spec", "template", "metadata", "annotations").Key(jobset.ExclusiveKey)
	}

	testCases := []struct {
		name                 string
		disableSchedulingAPI bool
		annotations          map[string]string
		replicatedJobs       []jobset.ReplicatedJob
		scheduling           *jobset.JobSetScheduling
		want                 field.ErrorList
	}{
		{
			name:           "no scheduling",
			annotations:    exclusive,
			replicatedJobs: []jobset.ReplicatedJob{rjob("workers", exclusive, exclusive)},
		},
		{
			name:                 "feature gate disabled",
			disableSchedulingAPI: true,
			annotations:          exclusive,
			replicatedJobs:       []jobset.ReplicatedJob{rjob("workers", nil, nil)},
			scheduling:           &jobset.JobSetScheduling{},
		},
		{
			name:           "scheduling without exclusive placement",
			replicatedJobs: []jobset.ReplicatedJob{rjob("workers", nil, nil)},
			scheduling:     &jobset.JobSetScheduling{},
		},
		{
			name:           "JobSet annotation is reported once",
			annotations:    exclusive,
			replicatedJobs: []jobset.ReplicatedJob{rjob("driver", nil, nil), rjob("workers", nil, nil)},
			scheduling:     &jobset.JobSetScheduling{},
			want:           field.ErrorList{field.Forbidden(jobSetPath, exclusivePlacementWithSchedulingErrMsg)},
		},
		{
			name:           "JobSet annotation with top-level basic",
			annotations:    exclusive,
			replicatedJobs: []jobset.ReplicatedJob{rjob("workers", nil, nil)},
			scheduling:     &jobset.JobSetScheduling{SchedulingPolicy: basic},
			want:           field.ErrorList{field.Forbidden(jobSetPath, exclusivePlacementWithSchedulingErrMsg)},
		},
		{
			name:           "JobSet annotation with the node-selector strategy",
			annotations:    exclusiveWithNodeSelector,
			replicatedJobs: []jobset.ReplicatedJob{rjob("workers", nil, nil)},
			scheduling:     &jobset.JobSetScheduling{},
			want:           field.ErrorList{field.Forbidden(jobSetPath, exclusivePlacementWithSchedulingErrMsg)},
		},
		{
			name:           "ReplicatedJob annotation",
			replicatedJobs: []jobset.ReplicatedJob{rjob("driver", nil, nil), rjob("workers", exclusive, nil)},
			scheduling: &jobset.JobSetScheduling{
				ReplicatedJobs: []jobset.ReplicatedJobScheduling{
					{TargetReplicatedJobs: []string{"workers"}, SchedulingPolicy: basic},
				},
			},
			want: field.ErrorList{field.Forbidden(rjobPath(1), exclusivePlacementWithSchedulingErrMsg)},
		},
		{
			name:           "pod template annotation",
			replicatedJobs: []jobset.ReplicatedJob{rjob("workers", nil, exclusiveWithNodeSelector)},
			scheduling:     &jobset.JobSetScheduling{},
			want:           field.ErrorList{field.Forbidden(podPath(0), exclusivePlacementWithSchedulingErrMsg)},
		},
		{
			name:           "every annotation is reported",
			annotations:    exclusive,
			replicatedJobs: []jobset.ReplicatedJob{rjob("driver", exclusive, nil), rjob("workers", nil, exclusive)},
			scheduling:     &jobset.JobSetScheduling{},
			want: field.ErrorList{
				field.Forbidden(jobSetPath, exclusivePlacementWithSchedulingErrMsg),
				field.Forbidden(rjobPath(0), exclusivePlacementWithSchedulingErrMsg),
				field.Forbidden(podPath(1), exclusivePlacementWithSchedulingErrMsg),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, !tc.disableSchedulingAPI)
			js := &jobset.JobSet{
				ObjectMeta: metav1.ObjectMeta{Name: "js", Annotations: tc.annotations},
				Spec: jobset.JobSetSpec{
					ReplicatedJobs: tc.replicatedJobs,
					Scheduling:     tc.scheduling,
				},
			}
			assert.Equal(t, tc.want, validateExclusivePlacementWithScheduling(js))
		})
	}
}

// The coordinator is validated from one place on update, so an update that both
// moves the coordinator and resizes its ReplicatedJob reports the problem once.
func TestValidateUpdateCoordinatorErrorReportedOnce(t *testing.T) {
	features.SetFeatureGateDuringTest(t, features.ElasticJobSet, true)
	validObjectMeta := metav1.ObjectMeta{Name: "js", Namespace: "default"}
	oldJs := &jobset.JobSet{
		ObjectMeta: validObjectMeta,
		Spec: jobset.JobSetSpec{
			Coordinator:    &jobset.Coordinator{ReplicatedJob: "workers", JobIndex: 0, PodIndex: 1},
			ReplicatedJobs: elasticCoordinatorReplicatedJobs(4),
		},
	}
	newJs := &jobset.JobSet{
		ObjectMeta: validObjectMeta,
		Spec: jobset.JobSetSpec{
			Coordinator:    &jobset.Coordinator{ReplicatedJob: "workers", JobIndex: 0, PodIndex: 3},
			ReplicatedJobs: elasticCoordinatorReplicatedJobs(2),
		},
	}
	webhook := &jobSetWebhook{client: fake.NewFakeClient()}
	_, err := webhook.ValidateUpdate(context.TODO(), oldJs, newJs)
	var statusErr *apierrors.StatusError
	require.ErrorAs(t, err, &statusErr)
	causes := statusErr.ErrStatus.Details.Causes
	require.Len(t, causes, 1, "causes: %v", causes)
	assert.Equal(t, "spec.coordinator", causes[0].Field)
	assert.Contains(t, causes[0].Message, "coordinator pod index 3 is invalid for replicatedJob workers job index 0")
}

// topLevelGangJobSet returns a JobSet with two Indexed ReplicatedJobs of 20000
// replicas each, gang scheduled as a single top-level PodGroup.
func topLevelGangJobSet(parallelism int32) *jobset.JobSet {
	rJob := func(name string) jobset.ReplicatedJob {
		return jobset.ReplicatedJob{
			Name:     name,
			Replicas: 20000,
			Template: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					CompletionMode: ptr.To(batchv1.IndexedCompletion),
					Parallelism:    ptr.To(parallelism),
					Completions:    ptr.To(parallelism),
				},
			},
		}
	}
	return &jobset.JobSet{
		ObjectMeta: metav1.ObjectMeta{Name: "js", Namespace: "default"},
		Spec: jobset.JobSetSpec{
			ReplicatedJobs: []jobset.ReplicatedJob{rJob("rjob-a"), rJob("rjob-b")},
			Scheduling: &jobset.JobSetScheduling{
				SchedulingPolicy: &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingPolicy{
					Gang: &schedulingv1alpha3.WorkloadCompositePodGroupGangSchedulingPolicy{},
				},
			},
		},
	}
}

func TestValidateUpdateTopLevelGangPodCount(t *testing.T) {
	const podCountMsg = "the total represented pod count across all replicatedJobs must not exceed"
	suspend := func(js *jobset.JobSet) *jobset.JobSet {
		js.Spec.Suspend = ptr.To(true)
		js.Status.Conditions = []metav1.Condition{{Type: string(jobset.JobSetSuspended), Status: metav1.ConditionTrue}}
		return js
	}
	testCases := []struct {
		name          string
		oldJs         *jobset.JobSet
		js            *jobset.JobSet
		wantPodCounts int
	}{
		{
			name:          "scaling up over the limit is rejected",
			oldJs:         topLevelGangJobSet(2),
			js:            topLevelGangJobSet(60000),
			wantPodCounts: 1,
		},
		{
			name:  "scaling down a JobSet that is already over the limit is allowed",
			oldJs: topLevelGangJobSet(60000),
			js:    topLevelGangJobSet(59000),
		},
		{
			name:  "suspending a JobSet that is already over the limit is allowed",
			oldJs: topLevelGangJobSet(60000),
			js: func() *jobset.JobSet {
				js := topLevelGangJobSet(60000)
				js.Spec.Suspend = ptr.To(true)
				return js
			}(),
		},
		{
			name:  "scaling up while replacing scheduling on a suspended JobSet is reported once",
			oldJs: suspend(topLevelGangJobSet(2)),
			js: func() *jobset.JobSet {
				js := suspend(topLevelGangJobSet(60000))
				js.Spec.Scheduling.SchedulingConstraints = &schedulingv1alpha3.WorkloadCompositePodGroupSchedulingConstraints{
					Topology: []schedulingv1alpha3.WorkloadTopologyConstraint{{Key: "topology.kubernetes.io/zone"}},
				}
				return js
			}(),
			wantPodCounts: 1,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			features.SetFeatureGateDuringTest(t, features.ElasticJobSet, true)
			features.SetFeatureGateDuringTest(t, features.JobSetWorkloadAwareSchedulingAPI, true)
			webhook := &jobSetWebhook{client: fake.NewFakeClient()}
			_, err := webhook.ValidateUpdate(context.TODO(), tc.oldJs, tc.js)
			got := 0
			if err != nil {
				var statusErr *apierrors.StatusError
				require.ErrorAs(t, err, &statusErr)
				for _, cause := range statusErr.ErrStatus.Details.Causes {
					if strings.Contains(cause.Message, podCountMsg) {
						got++
					} else {
						assert.Failf(t, "unexpected cause", "%s: %s", cause.Field, cause.Message)
					}
				}
			}
			assert.Equal(t, tc.wantPodCounts, got, "pod count errors, err: %v", err)
		})
	}
}
