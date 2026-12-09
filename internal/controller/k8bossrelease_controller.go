package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8boss.io/operator/api/v1alpha1"
)

const ReleaseNamespace = "k8boss-system"

const (
	releaseName     = "k8boss"
	releaseRegistry = "image-registry.openshift-image-registry.svc:5000/k8boss-system"
	helmBinary      = "/usr/local/bin/helm"
	releaseChart    = "/release-chart/k8boss.tgz"
)

var (
	releaseCommitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
	releaseDigestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

type K8BossReleaseReconciler struct {
	client.Client
	APIReader   client.Reader
	ChartSHA256 string
}

type helmReleaseState struct {
	Version int `json:"version"`
	Info    struct {
		Status string `json:"status"`
	} `json:"info"`
	Config struct {
		Image struct {
			Registry string `json:"registry"`
		} `json:"image"`
		Backend struct {
			Image string `json:"image"`
			Tag   string `json:"tag"`
		} `json:"backend"`
		Frontend struct {
			Image string `json:"image"`
			Tag   string `json:"tag"`
		} `json:"frontend"`
		Worker struct {
			Image string `json:"image"`
		} `json:"worker"`
	} `json:"config"`
}

func (r *K8BossReleaseReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&v1alpha1.K8BossRelease{}).Complete(r)
}

func (r *K8BossReleaseReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace != ReleaseNamespace || req.Name != releaseName {
		return ctrl.Result{}, nil
	}
	var cr v1alpha1.K8BossRelease
	if err := r.Get(ctx, req.NamespacedName, &cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !cr.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	report := func(status metav1.ConditionStatus, reason, message string) (ctrl.Result, error) {
		changed := meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
			Type: "Ready", Status: status, Reason: reason, Message: message, ObservedGeneration: cr.Generation,
		})
		if changed {
			if err := r.Status().Update(ctx, &cr); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: 20 * time.Second}, nil
	}
	if cr.Spec.Paused == nil || *cr.Spec.Paused {
		return report(metav1.ConditionFalse, "Paused", "Release reconciliation is paused.")
	}
	if !releaseCommitPattern.MatchString(cr.Spec.Commit) ||
		!releaseDigestPattern.MatchString(cr.Spec.BackendDigest) ||
		!releaseDigestPattern.MatchString(cr.Spec.FrontendDigest) ||
		(cr.Spec.WorkerDigest != "" && !releaseDigestPattern.MatchString(cr.Spec.WorkerDigest)) {
		return report(metav1.ConditionFalse, "InvalidImages", "A full commit and valid SHA-256 image digests are required.")
	}
	tag := "main-" + cr.Spec.Commit[:8]
	backendTag := tag + "@" + cr.Spec.BackendDigest
	frontendTag := tag + "@" + cr.Spec.FrontendDigest
	workerOverride, workerImage := desiredWorkerImage(backendTag, cr.Spec.WorkerDigest)
	helmState, err := readHelmRelease(ctx)
	if err != nil {
		return report(metav1.ConditionFalse, "HelmUnavailable", "Could not read the existing k8boss Helm release.")
	}
	if strings.HasPrefix(helmState.Info.Status, "pending-") {
		return report(metav1.ConditionFalse, "HelmPending", "A Helm operation is pending. Check release history before retrying.")
	}
	// The checked-in gbocplab2 values set registry explicitly. Empty image fields
	// mean the chart defaults. Reject other registries or repository overrides.
	if helmState.Config.Image.Registry != releaseRegistry ||
		(helmState.Config.Backend.Image != "" && helmState.Config.Backend.Image != "k8boss-backend") ||
		(helmState.Config.Frontend.Image != "" && helmState.Config.Frontend.Image != "k8boss-frontend") {
		return report(metav1.ConditionFalse, "UnexpectedRegistry", "The Helm release does not use the expected gbocplab2 registry and repositories.")
	}
	if helmState.Info.Status == "deployed" &&
		helmState.Config.Backend.Tag == backendTag && helmState.Config.Frontend.Tag == frontendTag &&
		helmState.Config.Worker.Image == workerOverride {
		ready, reason, err := r.workloadsReady(ctx, backendTag, frontendTag, workerImage)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !ready {
			return report(metav1.ConditionFalse, reason, "Waiting for backend, frontend, and worker on the requested digests.")
		}
		if cr.Status.HelmRevision != helmState.Version {
			cr.Status.HelmRevision = helmState.Version
			// Make the revision change persist even if the Ready condition is unchanged.
			if err := r.Status().Update(ctx, &cr); err != nil {
				return ctrl.Result{}, err
			}
		}
		return report(metav1.ConditionTrue, "RolledOut", "All three workloads are ready on the requested digests.")
	}
	if cr.Status.AttemptedGeneration == cr.Generation {
		return report(metav1.ConditionFalse, "UpgradeIncomplete", "Check Helm history and increment retryNonce to retry this generation.")
	}
	if helmState.Info.Status != "deployed" && helmState.Info.Status != "failed" {
		return report(metav1.ConditionFalse, "UnexpectedHelmState", "Expected an existing deployed or failed Helm release.")
	}
	chart, err := os.ReadFile(releaseChart)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(chart)) != r.ChartSHA256 {
		return report(metav1.ConditionFalse, "ChartUnverified", "The mounted Helm chart does not match the configured SHA-256.")
	}

	args := []string{"upgrade", releaseName, releaseChart, "--namespace", ReleaseNamespace,
		"--reuse-values", "--server-side=false", "--wait=hookOnly", "--timeout", "5m", "--history-max", "0",
		"--set-string", "backend.tag=" + backendTag + ",frontend.tag=" + frontendTag + ",worker.image=" + workerOverride}
	// A chart without worker.image can accept the value and ignore it. Preview
	// the exact upgrade before letting Helm replace the live worker template.
	if err := previewWorkerImage(ctx, args, workerImage); err != nil {
		return report(metav1.ConditionFalse, "WorkerImageUnverified", err.Error())
	}

	cr.Status.AttemptedGeneration = cr.Generation
	meta.SetStatusCondition(&cr.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: metav1.ConditionFalse, Reason: "Upgrading",
		Message: "Running the Helm migration and upgrade.", ObservedGeneration: cr.Generation,
	})
	if err := r.Status().Update(ctx, &cr); err != nil {
		return ctrl.Result{}, err
	}
	upgradeCtx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	// Keep the existing release and values. Hooks gate the upgrade; deployment
	// readiness is observed separately so a pre-existing unhealthy worker does
	// not roll back a healthy backend and frontend. Do not seize field ownership.
	err = exec.CommandContext(upgradeCtx, helmBinary, args...).Run()
	if err != nil {
		// Helm output can include rendered configuration. Never copy it to CR status.
		return report(metav1.ConditionFalse, "UpgradeFailed", "Helm upgrade failed. Check release history and migration events before retrying.")
	}
	return ctrl.Result{Requeue: true}, nil
}

func readHelmRelease(ctx context.Context) (helmReleaseState, error) {
	var state helmReleaseState
	readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(readCtx, helmBinary, "status", releaseName,
		"--namespace", ReleaseNamespace, "--output", "json").Output()
	if err != nil {
		return state, err
	}
	return state, json.Unmarshal(out, &state)
}

// Use the same digest reference as the live worker, without adding a tag
// that would change the pod template while pointing to identical content.
func desiredWorkerImage(backendTag, workerDigest string) (override, image string) {
	if workerDigest == "" {
		return "", releaseRegistry + "/k8boss-backend:" + backendTag
	}
	image = releaseRegistry + "/k8boss-backend@" + workerDigest
	return image, image
}

func previewWorkerImage(ctx context.Context, args []string, expected string) error {
	previewCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(previewCtx, helmBinary, append(args,
		"--dry-run=server", "--hide-secret", "--output", "json")...).Output()
	if err != nil {
		return fmt.Errorf("Helm upgrade preview failed. No upgrade was attempted.")
	}
	var release struct {
		Manifest string `json:"manifest"`
	}
	if err := json.Unmarshal(out, &release); err != nil {
		return fmt.Errorf("Could not read the Helm upgrade preview. No upgrade was attempted.")
	}
	image, err := renderedWorkerImage(release.Manifest)
	if err != nil || image != expected {
		return fmt.Errorf("The mounted chart does not render the requested worker image. No upgrade was attempted.")
	}
	return nil
}

func renderedWorkerImage(manifest string) (string, error) {
	decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(manifest), 4096)
	for {
		var object unstructured.Unstructured
		if err := decoder.Decode(&object); err != nil {
			if err == io.EOF {
				return "", fmt.Errorf("worker deployment is missing")
			}
			return "", err
		}
		if object.GetKind() != "Deployment" || object.GetName() != releaseName+"-worker" {
			continue
		}
		containers, _, err := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "containers")
		if err != nil {
			return "", err
		}
		for _, container := range containers {
			fields, ok := container.(map[string]interface{})
			if ok && fields["name"] == "worker" {
				image, _, err := unstructured.NestedString(fields, "image")
				return image, err
			}
		}
	}
}

func (r *K8BossReleaseReconciler) workloadsReady(ctx context.Context, backendTag, frontendTag, workerImage string) (bool, string, error) {
	for _, workload := range []struct{ component, image string }{
		{"backend", releaseRegistry + "/k8boss-backend:" + backendTag},
		{"frontend", releaseRegistry + "/k8boss-frontend:" + frontendTag},
		{"worker", workerImage},
	} {
		var deploy appsv1.Deployment
		key := client.ObjectKey{Namespace: ReleaseNamespace, Name: releaseName + "-" + workload.component}
		if err := r.APIReader.Get(ctx, key, &deploy); err != nil {
			return false, "WorkloadUnavailable", err
		}
		matches := false
		for _, container := range deploy.Spec.Template.Spec.Containers {
			if container.Name == workload.component && container.Image == workload.image {
				matches = true
			}
		}
		if !matches {
			return false, "ImageDrift", nil
		}
		replicas := int32(1)
		if deploy.Spec.Replicas != nil {
			replicas = *deploy.Spec.Replicas
		}
		if replicas == 0 || deploy.Status.ObservedGeneration != deploy.Generation ||
			deploy.Status.UpdatedReplicas != replicas || deploy.Status.Replicas != replicas ||
			deploy.Status.AvailableReplicas != replicas {
			return false, "RolloutPending", nil
		}
	}
	return true, "", nil
}
