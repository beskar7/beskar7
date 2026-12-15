/*
Copyright 2024 The Beskar7 Authors.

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
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr/funcr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// The Namespace watch is cluster-scoped, so its informer sees every namespace even when the manager cache is
// scoped; a map function that lists a namespace outside the scope gets an untyped error from the real cache.
var _ = Describe("Host pool Namespace watch under a scoped manager cache", func() {
	It("never lists a namespace outside the cache scope", func() {
		watchedNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "pool-scope-watched-"}}
		Expect(k8sClient.Create(ctx, watchedNs)).To(Succeed())
		outsideNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "pool-scope-outside-"}}
		Expect(k8sClient.Create(ctx, outsideNs)).To(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, watchedNs)).To(Succeed())
			Expect(k8sClient.Delete(ctx, outsideNs)).To(Succeed())
		})

		var listFailures atomic.Int32
		log := funcr.New(func(_, args string) {
			if strings.Contains(args, "Failed to list Beskar7Machines of a Namespace") {
				listFailures.Add(1)
			}
		}, funcr.Options{})

		skipNameValidation := true
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:                 k8sClient.Scheme(),
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
			Cache:                  cache.Options{DefaultNamespaces: map[string]cache.Config{watchedNs.Name: {}}},
			Controller:             config.Controller{SkipNameValidation: &skipNameValidation},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect((&Beskar7MachineReconciler{
			Client:               mgr.GetClient(),
			Scheme:               mgr.GetScheme(),
			Log:                  log,
			RedfishClientFactory: (&bmcGate{reachable: true}).factory(),
			HostPools:            true,
			WatchNamespaces:      []string{watchedNs.Name},
		}).SetupWithManager(mgr)).To(Succeed())

		mgrCtx, mgrCancel := context.WithCancel(ctx)
		DeferCleanup(mgrCancel)
		go func() {
			defer GinkgoRecover()
			Expect(mgr.Start(mgrCtx)).To(Succeed())
		}()
		Expect(mgr.GetCache().WaitForCacheSync(mgrCtx)).To(BeTrue())

		// The informer's initial list already covers every pre-existing namespace; the label change is a second event.
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(outsideNs), outsideNs)).To(Succeed())
		outsideNs.Labels = map[string]string{"tenant": "team-x"}
		Expect(k8sClient.Update(ctx, outsideNs)).To(Succeed())

		Consistently(listFailures.Load, 3*time.Second, 250*time.Millisecond).Should(BeZero())
	})
})
