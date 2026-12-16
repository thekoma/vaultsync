package main

import "k8s.io/apimachinery/pkg/runtime/schema"

const (
	// requestedAtAnnotation asks a Flux controller to reconcile now, outside its interval.
	requestedAtAnnotation = "reconcile.fluxcd.io/requestedAt"
	// forceAtAnnotation, set to the same value as requestedAt, makes
	// helm-controller run a Helm upgrade even when the release is in-sync.
	forceAtAnnotation = "reconcile.fluxcd.io/forceAt"
)

var (
	helmReleaseGVR = schema.GroupVersionResource{
		Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases",
	}
	kustomizationGVR = schema.GroupVersionResource{
		Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations",
	}
)

// fluxOwner returns the Flux object that applied a resource, read from the
// labels helm-controller and kustomize-controller put on everything they apply.
// A HelmRelease owner wins: a chart's objects carry both label sets when the
// HelmRelease itself comes from a Kustomization.
func fluxOwner(labels map[string]string) (gvr schema.GroupVersionResource, namespace, name string, ok bool) {
	owners := []struct {
		prefix string
		gvr    schema.GroupVersionResource
	}{
		{"helm.toolkit.fluxcd.io", helmReleaseGVR},
		{"kustomize.toolkit.fluxcd.io", kustomizationGVR},
	}
	for _, o := range owners {
		name, namespace = labels[o.prefix+"/name"], labels[o.prefix+"/namespace"]
		if name != "" && namespace != "" {
			return o.gvr, namespace, name, true
		}
	}
	return schema.GroupVersionResource{}, "", "", false
}

// reconcileTarget returns the Flux object to ask for a reconcile after a
// resource was refreshed. A watched HelmRelease is its own target: its vault
// refs live in its values, and its Kustomization would re-apply it unchanged.
func reconcileTarget(resource WatchedResource) (gvr schema.GroupVersionResource, namespace, name string, ok bool) {
	if resource.Kind == "HelmRelease" {
		return helmReleaseGVR, resource.Namespace, resource.Name, true
	}
	return fluxOwner(resource.Labels)
}

// reconcileAnnotations returns the annotations that make target re-apply its
// objects. A plain request is enough for a Kustomization, which re-applies on
// every reconcile. An in-sync HelmRelease does nothing on a plain request, so
// the chart's objects are only re-applied, and their vault refs re-resolved by
// the webhook, through a forced upgrade.
func reconcileAnnotations(target schema.GroupVersionResource, timestamp string) map[string]interface{} {
	ann := map[string]interface{}{requestedAtAnnotation: timestamp}
	if target == helmReleaseGVR {
		ann[forceAtAnnotation] = timestamp
	}
	return ann
}
