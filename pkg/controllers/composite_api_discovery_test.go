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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	schedulingv1beta1 "k8s.io/api/scheduling/v1beta1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
)

func compositeTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	utilruntime.Must(schedulingv1beta1.AddToScheme(s))
	return s
}

func compositeGVK(t *testing.T, s *runtime.Scheme) schema.GroupVersionKind {
	t.Helper()
	gvks, _, err := s.ObjectKinds(&schedulingv1beta1.CompositePodGroup{})
	require.NoError(t, err, "resolving CompositePodGroup GVK")
	return gvks[0]
}

func TestCompositePodGroupAPIServed(t *testing.T) {
	s := compositeTestScheme(t)
	gvk := compositeGVK(t, s)

	cases := map[string]struct {
		mapper     apimeta.RESTMapper
		wantServed bool
	}{
		"served when the mapper has the mapping": {
			mapper: func() apimeta.RESTMapper {
				m := apimeta.NewDefaultRESTMapper([]schema.GroupVersion{gvk.GroupVersion()})
				m.Add(gvk, apimeta.RESTScopeNamespace)
				return m
			}(),
			wantServed: true,
		},
		// An empty mapper returns a no-match error, which must be treated as
		// "not served" rather than a hard failure.
		"not served when the mapper has no mapping": {
			mapper:     apimeta.NewDefaultRESTMapper(nil),
			wantServed: false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			served, err := compositePodGroupAPIServed(s, tc.mapper)
			require.NoError(t, err)
			assert.Equal(t, tc.wantServed, served)
		})
	}
}
