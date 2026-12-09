package controller

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8boss.io/operator/api/v1alpha1"
)

const (
	testReleaseCommit  = "7bd76da8396b0829a6b5a2f3026fa45299e54431"
	testBackendDigest  = "sha256:e16f86c297ba537579339a6b8c8b87bf720420977c69d1b7e5a98610969d3960"
	testFrontendDigest = "sha256:ade9b7600d0d9a12a2df6c23f54bde9a9d99b459ade8eff0522df3eafd3d3aa2"
	testWorkerDigest   = "sha256:e4d31b84db4afa2e2e21f6de5afb795d87af85cd8d0519d8bfce3bb72eaf1e41"
)

func ensureReleaseNamespace(t *testing.T) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ReleaseNamespace}}
	if err := k8sC.Create(testCtx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func TestReleasePausesWithoutExplicitOptIn(t *testing.T) {
	ensureReleaseNamespace(t)
	release := &v1alpha1.K8BossRelease{
		ObjectMeta: metav1.ObjectMeta{Namespace: ReleaseNamespace, Name: releaseName},
		Spec: v1alpha1.K8BossReleaseSpec{
			Commit: testReleaseCommit, BackendDigest: testBackendDigest, FrontendDigest: testFrontendDigest,
		},
	}
	if err := k8sC.Create(testCtx, release); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sC.Delete(testCtx, release) })
	if release.Spec.Paused == nil || !*release.Spec.Paused {
		t.Fatal("API server did not default the release to paused")
	}
	r := K8BossReleaseReconciler{Client: k8sC, APIReader: k8sC}
	if _, err := r.Reconcile(testCtx, req(ReleaseNamespace, releaseName)); err != nil {
		t.Fatal(err)
	}
	if err := k8sC.Get(testCtx, client.ObjectKeyFromObject(release), release); err != nil {
		t.Fatal(err)
	}
	assertCondition(t, release.Status.Conditions, "Ready", metav1.ConditionFalse, "Paused")
	if release.Status.AttemptedGeneration != 0 {
		t.Fatalf("attempted Helm upgrade for a paused release: %+v", release.Status)
	}
}

func TestReleaseRequiresAllWorkloadsOnRequestedImages(t *testing.T) {
	ensureReleaseNamespace(t)
	backend := "main-7bd76da8@" + testBackendDigest
	frontend := "main-7bd76da8@" + testFrontendDigest
	_, workerImage := desiredWorkerImage(backend, testWorkerDigest)
	newDeployment := func(component, image string) *appsv1.Deployment {
		t.Helper()
		labels := map[string]string{"component": component}
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: ReleaseNamespace, Name: releaseName + "-" + component},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{Containers: []corev1.Container{
						{Name: component, Image: image},
					}},
				},
			},
		}
		if err := k8sC.Create(testCtx, deploy); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k8sC.Delete(testCtx, deploy) })
		deploy.Status = appsv1.DeploymentStatus{
			ObservedGeneration: deploy.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1,
		}
		if err := k8sC.Status().Update(testCtx, deploy); err != nil {
			t.Fatal(err)
		}
		return deploy
	}
	newDeployment("backend", releaseRegistry+"/k8boss-backend:"+backend)
	newDeployment("frontend", releaseRegistry+"/k8boss-frontend:"+frontend)
	worker := newDeployment("worker", workerImage)
	r := K8BossReleaseReconciler{APIReader: k8sC}
	check := func(wantReason string) {
		t.Helper()
		ready, reason, err := r.workloadsReady(testCtx, backend, frontend, workerImage)
		if err != nil || reason != wantReason || ready != (wantReason == "") {
			t.Fatalf("got ready=%v reason=%q err=%v; want reason %q", ready, reason, err, wantReason)
		}
	}
	check("")
	worker.Status.AvailableReplicas = 0
	if err := k8sC.Status().Update(testCtx, worker); err != nil {
		t.Fatal(err)
	}
	check("RolloutPending")

	worker.Spec.Template.Spec.Containers[0].Image = releaseRegistry + "/k8boss-backend:" + backend
	if err := k8sC.Update(testCtx, worker); err != nil {
		t.Fatal(err)
	}
	check("ImageDrift")
}

func TestDesiredWorkerImage(t *testing.T) {
	backendTag := "main-7bd76da8@" + testBackendDigest
	override, image := desiredWorkerImage(backendTag, "")
	if override != "" || image != releaseRegistry+"/k8boss-backend:"+backendTag {
		t.Fatalf("unset worker digest returned override=%q image=%q", override, image)
	}
	override, image = desiredWorkerImage(backendTag, testWorkerDigest)
	want := releaseRegistry + "/k8boss-backend@" + testWorkerDigest
	if override != want || image != want {
		t.Fatalf("separate worker digest returned override=%q image=%q", override, image)
	}
}

func TestRenderedWorkerImage(t *testing.T) {
	const manifest = `
apiVersion: v1
kind: Service
metadata:
  name: k8boss-worker
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: k8boss-worker
spec:
  template:
    spec:
      containers:
        - name: worker
          image: expected-worker
`
	if image, err := renderedWorkerImage(manifest); err != nil || image != "expected-worker" {
		t.Fatalf("rendered worker image=%q error=%v", image, err)
	}
	if _, err := renderedWorkerImage("kind: ConfigMap"); err == nil {
		t.Fatal("accepted a chart without the worker Deployment")
	}
}
