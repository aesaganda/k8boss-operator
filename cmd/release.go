package main

import (
	"encoding/hex"
	"fmt"
	"os"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"k8boss.io/operator/internal/controller"
)

func runReleaseController(metricsAddr, probeAddr string) error {
	sha := os.Getenv("K8BOSS_RELEASE_CHART_SHA256")
	if hash, err := hex.DecodeString(sha); err != nil || len(hash) != 32 {
		return fmt.Errorf("K8BOSS_RELEASE_CHART_SHA256 must be a SHA-256 checksum")
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                  scheme,
		Cache:                   cache.Options{DefaultNamespaces: map[string]cache.Config{controller.ReleaseNamespace: {}}},
		Metrics:                 metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          true,
		LeaderElectionID:        "k8boss-release.k8boss.io",
		LeaderElectionNamespace: controller.ReleaseNamespace,
	})
	if err != nil {
		return err
	}
	reconciler := &controller.K8BossReleaseReconciler{
		Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), ChartSHA256: sha,
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}
