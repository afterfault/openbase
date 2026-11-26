// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package v1alpha1 is the OpenBase operator API (openbase.afterfault.dev/v1alpha1).
// +kubebuilder:object:generate=true
// +groupName=openbase.afterfault.dev
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersion of the OpenBase API.
var GroupVersion = schema.GroupVersion{Group: "openbase.afterfault.dev", Version: "v1alpha1"}

var (
	// SchemeBuilder registers the API types.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)
	// AddToScheme adds the API types to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &OpenBase{}, &OpenBaseList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
