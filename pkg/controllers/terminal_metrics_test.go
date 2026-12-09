/*
Copyright The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	jobset "sigs.k8s.io/jobset/api/jobset/v1alpha2"
	"sigs.k8s.io/jobset/pkg/constants"
	"sigs.k8s.io/jobset/pkg/metrics"
	testutils "sigs.k8s.io/jobset/pkg/util/testing"
)

// terminalMetricsReconciler builds a reconciler whose JobSet status updates
// fail with a conflict while *conflict is true.
func terminalMetricsReconciler(js *jobset.JobSet, conflict *bool, jobs ...*batchv1.Job) *JobSetReconciler {
	scheme := adlsScheme()
	objs := []client.Object{js}
	for _, j := range jobs {
		objs = append(objs, j)
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&jobset.JobSet{}, &batchv1.Job{}).
		WithIndex(&batchv1.Job{}, constants.JobsIndexByJobSetKey, adlsJobIndex).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if _, ok := obj.(*jobset.JobSet); ok && *conflict {
					return apierrors.NewConflict(schema.GroupResource{Group: jobset.GroupVersion.Group, Resource: "jobsets"}, obj.GetName(), nil)
				}
				return c.SubResource(subResourceName).Update(ctx, obj, opts...)
			},
		}).
		Build()
	return &JobSetReconciler{Client: c, Scheme: scheme, Record: events.NewFakeRecorder(32)}
}

func TestTerminalMetricsOnlyCountPersistedTransitions(t *testing.T) {
	cases := map[string]struct {
		finished batchv1.JobConditionType
		counter  func(name, ns string) float64
	}{
		"completed": {
			finished: batchv1.JobComplete,
			counter: func(name, ns string) float64 {
				return testutil.ToFloat64(metrics.CompletedTotal.WithLabelValues(name, ns))
			},
		},
		"failed": {
			finished: batchv1.JobFailed,
			counter: func(name, ns string) float64 {
				return testutil.ToFloat64(metrics.FailedTotal.WithLabelValues(name, ns))
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			js := testutils.MakeJobSet("terminal-metrics-"+name, "default").
				SuccessPolicy(&jobset.SuccessPolicy{Operator: jobset.OperatorAll}).
				ReplicatedJob(testutils.MakeReplicatedJob(adlsRJobName).
					Job(testutils.MakeJobTemplate("job", "default").Obj()).
					Replicas(1).
					Obj()).
				Obj()
			js.UID = types.UID("terminal-metrics-uid-" + name)
			conflict := true
			r := terminalMetricsReconciler(js, &conflict, adlsChildJob(js, 0, tc.finished))
			req := ctrl.Request{NamespacedName: types.NamespacedName{Name: js.Name, Namespace: js.Namespace}}
			ctx := context.Background()

			before := tc.counter(js.Name, js.Namespace)
			for range 3 {
				_, err := r.Reconcile(ctx, req)
				require.True(t, apierrors.IsConflict(err), "expected a conflict, got %v", err)
			}
			require.Equal(t, before, tc.counter(js.Name, js.Namespace), "metric must not move while the terminal status is not persisted")

			conflict = false
			_, err := r.Reconcile(ctx, req)
			require.NoError(t, err)
			require.Equal(t, before+1, tc.counter(js.Name, js.Namespace), "metric must count the persisted transition once")

			// The JobSet is now finished; further reconciles must not count it again.
			_, err = r.Reconcile(ctx, req)
			require.NoError(t, err)
			require.Equal(t, before+1, tc.counter(js.Name, js.Namespace))
		})
	}
}
