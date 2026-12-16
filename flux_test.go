package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"
)

var fixedNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func fluxObject(apiVersion, kind, namespace, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

func newTestRefresher(t *testing.T, objs ...runtime.Object) (*k8sRefresher, *fake.Clientset, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "flux-system", Name: "app-vault-values"}},
	)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		helmReleaseGVR:   "HelmReleaseList",
		kustomizationGVR: "KustomizationList",
	}, objs...)
	r := &k8sRefresher{
		client:            client,
		dynClient:         dyn,
		triggerAnnotation: "vaultsync/trigger",
		logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:               func() time.Time { return fixedNow },
	}
	return r, client, dyn
}

func patchedAnnotation(t *testing.T, action k8stesting.Action, key string) string {
	t.Helper()
	patch, ok := action.(k8stesting.PatchAction)
	if !ok {
		t.Fatalf("action %s %s is not a patch", action.GetVerb(), action.GetResource())
	}
	var body struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(patch.GetPatch(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Metadata.Annotations[key]
}

func TestFluxOwnerHelmLabelsWin(t *testing.T) {
	gvr, ns, name, ok := fluxOwner(map[string]string{
		"kustomize.toolkit.fluxcd.io/name":      "apps",
		"kustomize.toolkit.fluxcd.io/namespace": "flux-system",
		"helm.toolkit.fluxcd.io/name":           "atuin",
		"helm.toolkit.fluxcd.io/namespace":      "flux-system",
	})
	if !ok || gvr != helmReleaseGVR || ns != "flux-system" || name != "atuin" {
		t.Fatalf("fluxOwner = %v %s/%s %v, want HelmRelease flux-system/atuin", gvr, ns, name, ok)
	}
	if _, _, _, ok := fluxOwner(map[string]string{"helm.toolkit.fluxcd.io/name": "x"}); ok {
		t.Fatal("fluxOwner with a name but no namespace should be false")
	}
}

func TestRefreshSecretKustomizeOwner(t *testing.T) {
	r, client, dyn := newTestRefresher(t, fluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps"))
	err := r.Refresh(context.Background(), WatchedResource{
		APIVersion: "v1", Kind: "Secret", Namespace: "flux-system", Name: "app-vault-values",
		Labels: map[string]string{
			"kustomize.toolkit.fluxcd.io/name":      "apps",
			"kustomize.toolkit.fluxcd.io/namespace": "flux-system",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := fixedNow.Format(time.RFC3339Nano)
	if got := patchedAnnotation(t, client.Actions()[0], "vaultsync/trigger"); got != want {
		t.Errorf("secret trigger = %q, want %q", got, want)
	}
	acts := dyn.Actions()
	if len(acts) != 1 || acts[0].GetResource() != kustomizationGVR || acts[0].GetNamespace() != "flux-system" {
		t.Fatalf("dynamic actions = %v, want one patch on Kustomization flux-system/apps", acts)
	}
	if got := patchedAnnotation(t, acts[0], "reconcile.fluxcd.io/requestedAt"); got != want {
		t.Errorf("requestedAt = %q, want %q", got, want)
	}
	if got := patchedAnnotation(t, acts[0], "reconcile.fluxcd.io/forceAt"); got != "" {
		t.Errorf("forceAt on a Kustomization = %q, want none", got)
	}
	obj, err := dyn.Resource(kustomizationGVR).Namespace("flux-system").Get(context.Background(), "apps", metav1.GetOptions{})
	if err != nil || obj.GetAnnotations()["reconcile.fluxcd.io/requestedAt"] != want {
		t.Errorf("Kustomization not annotated: %v %v", obj, err)
	}
}

func TestRefreshArgoManagedUnchanged(t *testing.T) {
	r, client, dyn := newTestRefresher(t)
	err := r.Refresh(context.Background(), WatchedResource{
		APIVersion: "v1", Kind: "Secret", Namespace: "flux-system", Name: "app-vault-values",
		Labels: map[string]string{"app.kubernetes.io/instance": "app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(client.Actions()); n != 1 {
		t.Errorf("typed actions = %d, want 1 trigger patch", n)
	}
	if n := len(dyn.Actions()); n != 0 {
		t.Errorf("dynamic actions = %d, want 0", n)
	}
}

func TestRefreshHelmReleaseForcesItself(t *testing.T) {
	r, _, dyn := newTestRefresher(t,
		fluxObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "flux-system", "atuin"),
		fluxObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps"),
	)
	err := r.Refresh(context.Background(), WatchedResource{
		APIVersion: "helm.toolkit.fluxcd.io/v2", Kind: "HelmRelease", Namespace: "flux-system", Name: "atuin",
		Labels: map[string]string{
			"kustomize.toolkit.fluxcd.io/name":      "apps",
			"kustomize.toolkit.fluxcd.io/namespace": "flux-system",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	acts := dyn.Actions()
	if len(acts) != 2 || acts[0].GetResource() != helmReleaseGVR || acts[1].GetResource() != helmReleaseGVR {
		t.Fatalf("dynamic actions = %v, want trigger then force, both on the HelmRelease", acts)
	}
	if patchedAnnotation(t, acts[0], "vaultsync/trigger") == "" {
		t.Error("HelmRelease trigger annotation missing")
	}
	assertForced(t, acts[1])
}

// A chart-rendered Secret: only a forced upgrade re-applies it, because an
// in-sync HelmRelease ignores a plain reconcile request.
func TestRefreshSecretHelmOwnerForcesUpgrade(t *testing.T) {
	r, _, dyn := newTestRefresher(t, fluxObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "flux-system", "app"))
	err := r.Refresh(context.Background(), WatchedResource{
		APIVersion: "v1", Kind: "Secret", Namespace: "flux-system", Name: "app-vault-values",
		Labels: map[string]string{
			"helm.toolkit.fluxcd.io/name":      "app",
			"helm.toolkit.fluxcd.io/namespace": "flux-system",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	acts := dyn.Actions()
	if len(acts) != 1 || acts[0].GetResource() != helmReleaseGVR {
		t.Fatalf("dynamic actions = %v, want one patch on HelmRelease flux-system/app", acts)
	}
	assertForced(t, acts[0])
}

func assertForced(t *testing.T, action k8stesting.Action) {
	t.Helper()
	want := fixedNow.Format(time.RFC3339Nano)
	if got := patchedAnnotation(t, action, "reconcile.fluxcd.io/requestedAt"); got != want {
		t.Errorf("requestedAt = %q, want %q", got, want)
	}
	if got := patchedAnnotation(t, action, "reconcile.fluxcd.io/forceAt"); got != want {
		t.Errorf("forceAt = %q, want %q (helm-controller forces only when both match)", got, want)
	}
}

func TestDiscoverHelmReleasesAllNamespaces(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	hr := func(ns, name string, ann, labels map[string]string) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{APIVersion: "helm.toolkit.fluxcd.io/v2", Kind: "HelmRelease"},
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: ann, Labels: labels},
		}
	}
	labels := map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"}
	meta := metadatafake.NewSimpleMetadataClient(scheme,
		hr("flux-system", "atuin", map[string]string{"vaultsync/watch": "secret/data/atuin"}, labels),
		hr("other", "plain", nil, nil),
	)
	client := fake.NewSimpleClientset()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	got, err := NewDiscovery(client, meta, "argocd", "vaultsync/watch", logger).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("discovered %d resources, want 1: %+v", len(got), got)
	}
	r := got[0]
	if r.Kind != "HelmRelease" || r.APIVersion != "helm.toolkit.fluxcd.io/v2" || r.Namespace != "flux-system" ||
		r.Name != "atuin" || r.VaultPaths[0] != "atuin" || r.Labels["kustomize.toolkit.fluxcd.io/name"] != "apps" {
		t.Errorf("discovered %+v", r)
	}
}
