/*
Copyright 2026 The cert-manager Authors.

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

package versionchecker

import (
	"context"
	"errors"
	"maps"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsv1beta1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/cert-manager/cmctl/v2/internal/versionchecker"
)

func setupFakeVersionCheckerFromObjects(
	t *testing.T,
	funcs interceptor.Funcs,
	objs ...runtime.Object,
) *versionchecker.VersionChecker {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := kscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := apiextensionsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := apiextensionsv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cl := fake.
		NewClientBuilder().
		WithScheme(scheme).
		WithInterceptorFuncs(funcs).
		WithRuntimeObjects(objs...).
		Build()

	return versionchecker.NewFromClient(cl)
}

func testCertificateCRD(version string) *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name: "certificates.cert-manager.io",
			Labels: map[string]string{
				"app.kubernetes.io/version": version,
			},
		},
	}
}

func testWebhookServiceAndPod(namespace, serviceName, version string) (*corev1.Service, *corev1.Pod) {
	selector := map[string]string{
		"app.kubernetes.io/component": "webhook",
		"app.kubernetes.io/instance":  serviceName,
		"app.kubernetes.io/name":      "webhook",
	}

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      serviceName,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/version": version,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: selector,
		},
	}

	podLabels := make(map[string]string, len(selector)+1)
	maps.Copy(podLabels, selector)
	podLabels["app.kubernetes.io/version"] = version

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      serviceName + "-pod",
			Namespace: namespace,
			Labels:    podLabels,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "cert-manager-webhook",
					Image: "quay.io/jetstack/cert-manager-webhook:" + version,
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
		},
	}

	return svc, pod
}

func TestVersionCheckerDetectsVersionMismatchWithoutConversionWebhook(t *testing.T) {
	crd := testCertificateCRD("v1.15.3")
	svc, pod := testWebhookServiceAndPod("cert-manager", "cert-manager-webhook", "v1.16.0-beta.0")
	vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cert-manager-webhook",
		},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{
			{
				Name: "webhook.cert-manager.io",
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					Service: &admissionregistrationv1.ServiceReference{
						Namespace: "cert-manager",
						Name:      "cert-manager-webhook",
					},
				},
			},
		},
	}

	checker := setupFakeVersionCheckerFromObjects(t, interceptor.Funcs{}, crd, svc, pod, vwc)
	got, err := checker.Version(t.Context())
	if !errors.Is(err, versionchecker.ErrMultipleVersionsDetected) {
		t.Fatalf("expected ErrMultipleVersionsDetected, got err=%v version=%#v", err, got)
	}
	if got == nil {
		t.Fatal("expected non-nil version with sources on version mismatch")
	}
	if got.Detected != "" {
		t.Fatalf("expected empty detected version on mismatch, got %q", got.Detected)
	}

	wantSources := map[string]string{
		"crdLabelVersion":            "v1.15.3",
		"webhookServiceLabelVersion": "v1.16.0-beta.0",
		"webhookPodLabelVersion":     "v1.16.0-beta.0",
		"webhookPodImageVersion":     "v1.16.0-beta.0",
	}
	if !maps.Equal(got.Sources, wantSources) {
		t.Fatalf("sources mismatch: got %v, want %v", got.Sources, wantSources)
	}
}

func TestVersionCheckerWebhookConfigurationDiscovery(t *testing.T) {
	t.Run("CRD conversion webhook takes precedence over webhook configurations", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Webhook: &apiextensionsv1.WebhookConversion{
				ClientConfig: &apiextensionsv1.WebhookClientConfig{
					Service: &apiextensionsv1.ServiceReference{
						Namespace: "cert-manager",
						Name:      "crd-webhook",
					},
				},
			},
		}
		crdSvc, crdPod := testWebhookServiceAndPod("cert-manager", "crd-webhook", "v1.16.0")
		vwcSvc, vwcPod := testWebhookServiceAndPod("other-ns", "other-webhook", "v9.9.9")
		vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "other-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "other-ns",
							Name:      "other-webhook",
						},
					},
				},
			},
		}

		funcs := interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				switch list.(type) {
				case *admissionregistrationv1.ValidatingWebhookConfigurationList,
					*admissionregistrationv1.MutatingWebhookConfigurationList:
					t.Fatal("unexpected webhook configuration list when CRD conversion webhook is set")
				}
				return cl.List(ctx, list, opts...)
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd, crdSvc, crdPod, vwcSvc, vwcPod, vwc)
		got, err := checker.Version(t.Context())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Detected != "v1.16.0" {
			t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
		}
	})

	t.Run("no webhook configurations returns CRD label version cleanly", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")

		checker := setupFakeVersionCheckerFromObjects(t, interceptor.Funcs{}, crd)
		got, err := checker.Version(t.Context())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Detected != "v1.16.0" {
			t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
		}
		wantSources := map[string]string{
			"crdLabelVersion": "v1.16.0",
		}
		if !maps.Equal(got.Sources, wantSources) {
			t.Fatalf("sources mismatch: got %v, want %v", got.Sources, wantSources)
		}
	})

	t.Run("custom namespace and release via ValidatingWebhookConfiguration", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		svc, pod := testWebhookServiceAndPod("custom-ns", "my-release-webhook", "v1.16.0")
		vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "my-release-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "custom-ns",
							Name:      "my-release-webhook",
						},
					},
				},
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, interceptor.Funcs{}, crd, svc, pod, vwc)
		got, err := checker.Version(t.Context())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Detected != "v1.16.0" {
			t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
		}
		wantSources := map[string]string{
			"crdLabelVersion":            "v1.16.0",
			"webhookServiceLabelVersion": "v1.16.0",
			"webhookPodLabelVersion":     "v1.16.0",
			"webhookPodImageVersion":     "v1.16.0",
		}
		if !maps.Equal(got.Sources, wantSources) {
			t.Fatalf("sources mismatch: got %v, want %v", got.Sources, wantSources)
		}
	})

	t.Run("fallback to MutatingWebhookConfiguration when ValidatingWebhookConfiguration is absent", func(t *testing.T) {
		crd := testCertificateCRD("v1.15.3")
		svc, pod := testWebhookServiceAndPod("cert-manager", "cert-manager-webhook", "v1.16.0")
		incompleteMWC := &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "a-incomplete-webhook",
			},
			Webhooks: []admissionregistrationv1.MutatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "",
							Name:      "missing-ns",
						},
					},
				},
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "missing-name",
							Name:      "",
						},
					},
				},
			},
		}
		mwc := &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "z-cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.MutatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "cert-manager-webhook",
						},
					},
				},
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, interceptor.Funcs{}, crd, svc, pod, incompleteMWC, mwc)
		got, err := checker.Version(t.Context())
		if !errors.Is(err, versionchecker.ErrMultipleVersionsDetected) {
			t.Fatalf("expected ErrMultipleVersionsDetected, got err=%v version=%#v", err, got)
		}
		wantSources := map[string]string{
			"crdLabelVersion":            "v1.15.3",
			"webhookServiceLabelVersion": "v1.16.0",
			"webhookPodLabelVersion":     "v1.16.0",
			"webhookPodImageVersion":     "v1.16.0",
		}
		if !maps.Equal(got.Sources, wantSources) {
			t.Fatalf("sources mismatch: got %v, want %v", got.Sources, wantSources)
		}
	})

	t.Run("ignores unrelated, URL-only, incomplete, and stale webhook configurations", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		svc, pod := testWebhookServiceAndPod("cert-manager", "cert-manager-webhook", "v1.16.0")
		otherSvc, otherPod := testWebhookServiceAndPod("policy-ns", "policy-webhook", "v9.9.9")

		unrelated := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "a-policy-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "unrelated-policy-webhook",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "policy-ns",
							Name:      "policy-webhook",
						},
					},
				},
			},
		}
		urlOnlyAndIncomplete := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "b-incomplete-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
				},
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "",
							Name:      "missing-ns",
						},
					},
				},
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "missing-name",
							Name:      "",
						},
					},
				},
			},
		}
		staleVWC := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "c-stale-cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "old-namespace",
							Name:      "deleted-webhook",
						},
					},
				},
			},
		}
		realVWC := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "z-cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "cert-manager-webhook",
						},
					},
				},
			},
		}

		checker := setupFakeVersionCheckerFromObjects(
			t,
			interceptor.Funcs{},
			crd,
			svc,
			pod,
			otherSvc,
			otherPod,
			unrelated,
			urlOnlyAndIncomplete,
			staleVWC,
			realVWC,
		)
		got, err := checker.Version(t.Context())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Detected != "v1.16.0" {
			t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
		}
		if got.Sources["webhookServiceLabelVersion"] != "v1.16.0" {
			t.Fatalf("expected webhookServiceLabelVersion=v1.16.0, got %v", got.Sources)
		}
	})

	t.Run("deduplicates missing webhook services and returns NotFound when only stale webhooks exist", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		staleVWC := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "missing-webhook",
						},
					},
				},
			},
		}
		staleMWC := &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.MutatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "missing-webhook",
						},
					},
				},
			},
		}

		serviceGets := 0
		funcs := interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*corev1.Service); ok {
					serviceGets++
				}
				return cl.Get(ctx, key, obj, opts...)
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd, staleVWC, staleMWC)
		got, err := checker.Version(t.Context())
		if !apierrors.IsNotFound(err) {
			t.Fatalf("expected NotFound error for stale-only webhook service, got %v", err)
		}
		if serviceGets != 1 {
			t.Fatalf("expected duplicate service reference to be queried once, got %d", serviceGets)
		}
		if got == nil || got.Sources["crdLabelVersion"] != "v1.16.0" {
			t.Fatalf("expected crdLabelVersion to be preserved, got %#v", got)
		}
	})

	t.Run("short-circuits on non-NotFound non-Forbidden service lookup errors", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "cert-manager-webhook",
						},
					},
				},
			},
		}
		serviceErr := errors.New("service get failed")
		funcs := interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*corev1.Service); ok {
					return serviceErr
				}
				return cl.Get(ctx, key, obj, opts...)
			},
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*admissionregistrationv1.MutatingWebhookConfigurationList); ok {
					t.Fatal("unexpected MutatingWebhookConfiguration list after non-NotFound service error")
				}
				return cl.List(ctx, list, opts...)
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd, vwc)
		got, err := checker.Version(t.Context())
		if !errors.Is(err, serviceErr) {
			t.Fatalf("expected serviceErr, got %v", err)
		}
		if got == nil || got.Sources["crdLabelVersion"] != "v1.16.0" {
			t.Fatalf("expected crdLabelVersion to be preserved, got %#v", got)
		}
	})

	t.Run("ignores RBAC forbidden errors when getting webhook service via fallback", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "cert-manager-webhook",
						},
					},
				},
			},
		}
		svcForbidden := apierrors.NewForbidden(
			schema.GroupResource{Resource: "services"},
			"cert-manager-webhook",
			errors.New("forbidden"),
		)
		funcs := interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*corev1.Service); ok {
					return svcForbidden
				}
				return cl.Get(ctx, key, obj, opts...)
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd, vwc)
		got, err := checker.Version(t.Context())
		if err != nil {
			t.Fatalf("expected nil error on forbidden service lookup, got %v", err)
		}
		if got.Detected != "v1.16.0" {
			t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
		}
		wantSources := map[string]string{
			"crdLabelVersion": "v1.16.0",
		}
		if !maps.Equal(got.Sources, wantSources) {
			t.Fatalf("sources mismatch: got %v, want %v", got.Sources, wantSources)
		}
	})

	t.Run("ignores non-fatal webhook list errors (Forbidden, NotFound, NoKindMatch)", func(t *testing.T) {
		listErrCases := []struct {
			name string
			err  error
		}{
			{
				name: "Forbidden",
				err: apierrors.NewForbidden(
					schema.GroupResource{Group: admissionregistrationv1.GroupName, Resource: "validatingwebhookconfigurations"},
					"",
					errors.New("forbidden"),
				),
			},
			{
				name: "NotFound",
				err: apierrors.NewNotFound(
					schema.GroupResource{Group: admissionregistrationv1.GroupName, Resource: "validatingwebhookconfigurations"},
					"",
				),
			},
			{
				name: "NoKindMatch",
				err: &meta.NoKindMatchError{
					GroupKind: schema.GroupKind{Group: admissionregistrationv1.GroupName, Kind: "ValidatingWebhookConfiguration"},
				},
			},
		}

		for _, tc := range listErrCases {
			t.Run(tc.name, func(t *testing.T) {
				crd := testCertificateCRD("v1.16.0")
				funcs := interceptor.Funcs{
					List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						switch list.(type) {
						case *admissionregistrationv1.ValidatingWebhookConfigurationList,
							*admissionregistrationv1.MutatingWebhookConfigurationList:
							return tc.err
						default:
							return cl.List(ctx, list, opts...)
						}
					},
				}

				checker := setupFakeVersionCheckerFromObjects(t, funcs, crd)
				got, err := checker.Version(t.Context())
				if err != nil {
					t.Fatalf("expected nil error on %s webhook list, got %v", tc.name, err)
				}
				if got.Detected != "v1.16.0" {
					t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
				}
				wantSources := map[string]string{
					"crdLabelVersion": "v1.16.0",
				}
				if !maps.Equal(got.Sources, wantSources) {
					t.Fatalf("sources mismatch: got %v, want %v", got.Sources, wantSources)
				}
			})
		}
	})

	t.Run("falls back to MutatingWebhookConfiguration when listing ValidatingWebhookConfiguration fails", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		svc, pod := testWebhookServiceAndPod("cert-manager", "cert-manager-webhook", "v1.16.0")
		mwc := &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cert-manager-webhook",
			},
			Webhooks: []admissionregistrationv1.MutatingWebhook{
				{
					Name: "webhook.cert-manager.io",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "cert-manager",
							Name:      "cert-manager-webhook",
						},
					},
				},
			},
		}

		funcs := interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*admissionregistrationv1.ValidatingWebhookConfigurationList); ok {
					return errors.New("validating webhook list failed")
				}
				return cl.List(ctx, list, opts...)
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd, svc, pod, mwc)
		got, err := checker.Version(t.Context())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Detected != "v1.16.0" {
			t.Fatalf("expected detected version v1.16.0, got %q", got.Detected)
		}
		if got.Sources["webhookServiceLabelVersion"] != "v1.16.0" {
			t.Fatalf("expected webhookServiceLabelVersion=v1.16.0, got %v", got.Sources)
		}
	})

	t.Run("returns error when ValidatingWebhookConfiguration list fails and MutatingWebhookConfiguration has no match", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		validatingErr := errors.New("validating webhook list failed")

		funcs := interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*admissionregistrationv1.ValidatingWebhookConfigurationList); ok {
					return validatingErr
				}
				return cl.List(ctx, list, opts...)
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd)
		got, err := checker.Version(t.Context())
		if !errors.Is(err, validatingErr) {
			t.Fatalf("expected validatingErr, got %v", err)
		}
		if got == nil || got.Sources["crdLabelVersion"] != "v1.16.0" {
			t.Fatalf("expected crdLabelVersion to be preserved, got %#v", got)
		}
	})

	t.Run("returns joined error when both webhook configuration lists fail with non-RBAC errors", func(t *testing.T) {
		crd := testCertificateCRD("v1.16.0")
		validatingErr := errors.New("validating webhook list failed")
		mutatingErr := errors.New("mutating webhook list failed")

		funcs := interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				switch list.(type) {
				case *admissionregistrationv1.ValidatingWebhookConfigurationList:
					return validatingErr
				case *admissionregistrationv1.MutatingWebhookConfigurationList:
					return mutatingErr
				default:
					return cl.List(ctx, list, opts...)
				}
			},
		}

		checker := setupFakeVersionCheckerFromObjects(t, funcs, crd)
		got, err := checker.Version(t.Context())
		if !errors.Is(err, validatingErr) || !errors.Is(err, mutatingErr) {
			t.Fatalf("expected joined validating and mutating list errors, got %v", err)
		}
		if got == nil || got.Sources["crdLabelVersion"] != "v1.16.0" {
			t.Fatalf("expected crdLabelVersion to be preserved, got %#v", got)
		}
	})
}

func TestNewRegistersAdmissionRegistrationScheme(t *testing.T) {
	scheme := runtime.NewScheme()
	_, err := versionchecker.New(&rest.Config{Host: "k8s-api"}, scheme)
	if err != nil {
		t.Fatalf("unexpected error creating version checker: %v", err)
	}
	if !scheme.IsGroupRegistered(admissionregistrationv1.GroupName) {
		t.Fatalf("expected %q group to be registered in scheme", admissionregistrationv1.GroupName)
	}
}
