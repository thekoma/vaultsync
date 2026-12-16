package main

import "k8s.io/apimachinery/pkg/runtime/schema"

// requestedAtAnnotation asks a Flux controller to reconcile now, outside its interval.
const requestedAtAnnotation = "reconcile.fluxcd.io/requestedAt"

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
