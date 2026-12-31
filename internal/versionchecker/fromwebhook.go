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

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// certManagerWebhookName is the standard webhook entry name used by
// cert-manager's Helm charts and static manifests.
const certManagerWebhookName = "webhook.cert-manager.io"

func (o *VersionChecker) extractVersionFromWebhookConfigurations(ctx context.Context) error {
	seen := make(map[client.ObjectKey]struct{})
	var firstNotFoundErr error

	validatingConfigs := &admissionregistrationv1.ValidatingWebhookConfigurationList{}
	validatingErr := ignoreNonFatalWebhookListError(o.client.List(ctx, validatingConfigs))
	if validatingErr == nil {
		var refs []client.ObjectKey
		for _, cfg := range validatingConfigs.Items {
			for _, wh := range cfg.Webhooks {
				if key, ok := certManagerWebhookServiceKey(wh.Name, wh.ClientConfig.Service); ok {
					refs = append(refs, key)
				}
			}
		}

		matched, err := o.tryExtractVersionFromWebhookServices(ctx, refs, seen)
		if matched {
			return err
		}
		if err != nil {
			firstNotFoundErr = err
		}
	}

	mutatingConfigs := &admissionregistrationv1.MutatingWebhookConfigurationList{}
	mutatingErr := ignoreNonFatalWebhookListError(o.client.List(ctx, mutatingConfigs))
	if mutatingErr == nil {
		var refs []client.ObjectKey
		for _, cfg := range mutatingConfigs.Items {
			for _, wh := range cfg.Webhooks {
				if key, ok := certManagerWebhookServiceKey(wh.Name, wh.ClientConfig.Service); ok {
					refs = append(refs, key)
				}
			}
		}

		matched, err := o.tryExtractVersionFromWebhookServices(ctx, refs, seen)
		if matched {
			return err
		}
		if err != nil && firstNotFoundErr == nil {
			firstNotFoundErr = err
		}
	}

	return errors.Join(validatingErr, mutatingErr, firstNotFoundErr)
}

func (o *VersionChecker) tryExtractVersionFromWebhookServices(
	ctx context.Context,
	refs []client.ObjectKey,
	seen map[client.ObjectKey]struct{},
) (bool, error) {
	var firstNotFoundErr error
	for _, key := range refs {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}

		err := o.extractVersionFromService(ctx, key.Namespace, key.Name)
		if err == nil {
			return true, nil
		}
		if apierrors.IsForbidden(err) {
			continue
		}
		if apierrors.IsNotFound(err) {
			if firstNotFoundErr == nil {
				firstNotFoundErr = err
			}
			continue
		}
		return true, err
	}

	return false, firstNotFoundErr
}

func certManagerWebhookServiceKey(
	webhookName string,
	svc *admissionregistrationv1.ServiceReference,
) (client.ObjectKey, bool) {
	if webhookName != certManagerWebhookName || svc == nil || svc.Namespace == "" || svc.Name == "" {
		return client.ObjectKey{}, false
	}

	return client.ObjectKey{Namespace: svc.Namespace, Name: svc.Name}, true
}

func ignoreNonFatalWebhookListError(err error) error {
	if apierrors.IsForbidden(err) || apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil
	}
	return err
}
