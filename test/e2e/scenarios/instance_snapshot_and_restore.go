package scenarios

import (
	"fmt"
	"time"

	"github.com/canonical/lxd/shared/api"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"

	"github.com/canonical/microcloud/microcloud/test/e2e/framework"
	"github.com/canonical/microcloud/microcloud/test/e2e/framework/lxd"
)

// snapshotConfigKey is the user config key used to check that a snapshot restore also restores
// instance configuration.
const snapshotConfigKey = "user.e2e-snapshot"

// snapshotReadyTimeout bounds how long an instance may take after starting before commands can be
// run inside it. VMs need time to boot and start their agent.
const snapshotReadyTimeout = 6 * time.Minute

var _ = ginkgo.Describe("Instance snapshot and restore", ginkgo.Label("risk-low", "builtin"), ginkgo.Ordered, func() {
	var (
		conn                 *lxd.Connection
		members              []string
		containerFingerprint string
		vmFingerprint        string
	)

	ginkgo.BeforeAll(func() {
		p, err := framework.GetProvisioner()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		containerFingerprint, vmFingerprint, err = p.EnsureBaseImages(framework.ProjectName, framework.SkipLaunchVMs())
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		conn, err = framework.GetRemoteConnection()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		members, err = conn.GetClusterMembers()
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(members).NotTo(gomega.BeEmpty())
	})

	// rootDiskDevices returns a device configuration containing only a root disk on pool.
	rootDiskDevices := func(pool string) map[string]map[string]string {
		return map[string]map[string]string{
			"root": {
				"type": "disk",
				"pool": pool,
				"path": "/",
			},
		}
	}

	// waitReady waits until instance is running and commands can be run inside it.
	waitReady := func(instance string) {
		gomega.Eventually(func(g gomega.Gomega) {
			status, err := lxd.GetInstanceStatus(conn, instance)
			g.Expect(err).NotTo(gomega.HaveOccurred())
			g.Expect(status).To(gomega.Equal(api.Running.String()))
		}).WithTimeout(lxd.DefaultEventuallyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())

		gomega.Eventually(func(g gomega.Gomega) {
			_, stderr, rc, err := lxd.ExecInInstanceOn(conn.Server(), instance, []string{"true"}, nil, lxd.DefaultEventuallyTimeout)
			g.Expect(err).NotTo(gomega.HaveOccurred(), "stderr: %s", stderr)
			g.Expect(rc).To(gomega.Equal(0))
		}).WithTimeout(snapshotReadyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())
	}

	// launch launches an instance of the given type on pool, targeted at the first cluster member,
	// registers its cleanup, and waits until commands can be run inside it. It returns the
	// instance's name.
	launch := func(instanceType api.InstanceType, pool string) string {
		if instanceType == api.InstanceTypeVM && framework.SkipLaunchVMs() {
			ginkgo.Skip("VM launches are disabled by SKIP_VM_LAUNCH")
		}

		skipUnlessPool(pool)

		fingerprint := containerFingerprint
		if instanceType == api.InstanceTypeVM {
			fingerprint = vmFingerprint
		}

		name := lxd.RandomInstanceName("e2e-snapshot-")

		ginkgo.By(fmt.Sprintf("Launching a %s on the %q pool, targeted at %q", instanceType, pool, members[0]))
		ginkgo.DeferCleanup(lxd.DeleteInstance, conn, name)

		err := lxd.LaunchInstance(conn, lxd.Spec{
			Name:        name,
			Type:        instanceType,
			Target:      members[0],
			Fingerprint: fingerprint,
			Profile:     framework.ProfileName,
			// The root disk is overridden rather than inherited from the profile, so the
			// instance lands on the pool under test.
			Devices: rootDiskDevices(pool),
		})
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		waitReady(name)

		return name
	}

	// start starts instance and waits until commands can be run inside it.
	start := func(instance string) {
		err := lxd.EnsureInstanceState(conn, instance, api.Running)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		waitReady(instance)
	}

	// stop stops instance and waits until it is stopped.
	stop := func(instance string) {
		err := lxd.EnsureInstanceState(conn, instance, api.Stopped)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())

		gomega.Eventually(func(g gomega.Gomega) {
			status, err := lxd.GetInstanceStatus(conn, instance)
			g.Expect(err).NotTo(gomega.HaveOccurred())
			g.Expect(status).To(gomega.Equal(api.Stopped.String()))
		}).WithTimeout(lxd.DefaultEventuallyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())
	}

	// seed seeds integrity data inside instance and returns its fingerprint. The write is retried,
	// since an exec immediately after an instance starts can transiently fail while its networking
	// settles.
	seed := func(instance string) lxd.Fingerprint {
		var fingerprint lxd.Fingerprint

		gomega.Eventually(func(g gomega.Gomega) {
			var err error
			fingerprint, err = lxd.SeedIntegrityData(conn, instance)
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}).WithTimeout(lxd.DefaultEventuallyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())

		return fingerprint
	}

	// mutate changes the integrity data inside instance and returns its new fingerprint, which
	// must differ from previous. The write is retried, since an exec immediately after an instance
	// starts can transiently fail while its networking settles.
	mutate := func(instance string, previous lxd.Fingerprint) lxd.Fingerprint {
		var fingerprint lxd.Fingerprint

		gomega.Eventually(func(g gomega.Gomega) {
			var err error
			fingerprint, err = lxd.MutateIntegrityData(conn, instance)
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}).WithTimeout(lxd.DefaultEventuallyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())

		gomega.Expect(fingerprint).NotTo(gomega.Equal(previous))

		return fingerprint
	}

	// fingerprintOf returns the integrity fingerprint of instance. The read is retried, since an
	// exec immediately after an instance starts can transiently fail while its networking settles.
	fingerprintOf := func(instance string) lxd.Fingerprint {
		var fingerprint lxd.Fingerprint

		gomega.Eventually(func(g gomega.Gomega) {
			var err error
			fingerprint, err = lxd.ReadIntegrityFingerprint(conn, instance)
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}).WithTimeout(lxd.DefaultEventuallyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())

		return fingerprint
	}

	// deleteMarker deletes the marker file and its symlink inside instance. The delete is retried,
	// since an exec immediately after an instance starts can transiently fail while its networking
	// settles.
	deleteMarker := func(instance string) {
		gomega.Eventually(func(g gomega.Gomega) {
			err := lxd.DeleteIntegrityMarker(conn, instance)
			g.Expect(err).NotTo(gomega.HaveOccurred())
		}).WithTimeout(lxd.DefaultEventuallyTimeout).WithPolling(lxd.DefaultRetryInterval).Should(gomega.Succeed())
	}

	ginkgo.DescribeTable("snapshot and restore instance data",
		func(instanceType api.InstanceType, pool string, stopped bool) {
			instance := launch(instanceType, pool)

			ginkgo.By("Seeding integrity data")
			seeded := seed(instance)

			if stopped {
				ginkgo.By("Stopping the instance")
				stop(instance)
			}

			ginkgo.By("Creating snapshot snap0")
			ginkgo.DeferCleanup(lxd.DeleteInstanceSnapshot, conn, instance, "snap0")

			err := lxd.CreateInstanceSnapshot(conn, instance, "snap0")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			if stopped {
				start(instance)
			}

			ginkgo.By("Modifying the payload and deleting the marker file")
			mutate(instance, seeded)

			deleteMarker(instance)

			if stopped {
				ginkgo.By("Stopping the instance")
				stop(instance)
			}

			ginkgo.By("Restoring the instance to snap0")
			err = lxd.RestoreInstanceSnapshot(conn, instance, "snap0")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			start(instance)

			ginkgo.By("Verifying the data matches the snapshot")
			gomega.Expect(fingerprintOf(instance)).To(gomega.Equal(seeded))
		},
		ginkgo.Entry("when the instance is a running container on the remote pool", api.InstanceTypeContainer, lxd.RemotePool, false),
		ginkgo.Entry("when the instance is a stopped container on the remote pool", api.InstanceTypeContainer, lxd.RemotePool, true),
		ginkgo.Entry("when the instance is a running container on the local pool", api.InstanceTypeContainer, lxd.LocalPool, false),
		ginkgo.Entry("when the instance is a stopped container on the local pool", api.InstanceTypeContainer, lxd.LocalPool, true),
		ginkgo.Entry("when the instance is a running VM on the remote pool", api.InstanceTypeVM, lxd.RemotePool, false),
		ginkgo.Entry("when the instance is a stopped VM on the remote pool", api.InstanceTypeVM, lxd.RemotePool, true),
		ginkgo.Entry("when the instance is a running VM on the local pool", api.InstanceTypeVM, lxd.LocalPool, false),
		ginkgo.Entry("when the instance is a stopped VM on the local pool", api.InstanceTypeVM, lxd.LocalPool, true),
	)

	ginkgo.DescribeTable("restore instance configuration from a snapshot",
		func(instanceType api.InstanceType, pool string) {
			instance := launch(instanceType, pool)

			ginkgo.By(fmt.Sprintf("Setting %s=before and creating snapshot snap0", snapshotConfigKey))
			err := lxd.SetInstanceConfig(conn, instance, snapshotConfigKey, "before")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			ginkgo.DeferCleanup(lxd.DeleteInstanceSnapshot, conn, instance, "snap0")

			err = lxd.CreateInstanceSnapshot(conn, instance, "snap0")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			ginkgo.By(fmt.Sprintf("Setting %s=after", snapshotConfigKey))
			err = lxd.SetInstanceConfig(conn, instance, snapshotConfigKey, "after")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			ginkgo.By("Restoring the instance to snap0")
			err = lxd.RestoreInstanceSnapshot(conn, instance, "snap0")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			value, err := lxd.GetInstanceConfig(conn, instance, snapshotConfigKey)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(value).To(gomega.Equal("before"))
		},
		ginkgo.Entry("when the instance is a container", api.InstanceTypeContainer, lxd.RemotePool),
		ginkgo.Entry("when the instance is a VM", api.InstanceTypeVM, lxd.RemotePool),
	)

	ginkgo.DescribeTable("manage multiple snapshots",
		func(instanceType api.InstanceType, pool string) {
			instance := launch(instanceType, pool)
			snapshots := []string{"snap0", "snap1", "snap2"}
			fingerprints := make([]lxd.Fingerprint, len(snapshots))

			for i, snapshot := range snapshots {
				ginkgo.By("Writing integrity data and creating snapshot " + snapshot)
				if i == 0 {
					fingerprints[i] = seed(instance)
				} else {
					fingerprints[i] = mutate(instance, fingerprints[i-1])
				}

				ginkgo.DeferCleanup(lxd.DeleteInstanceSnapshot, conn, instance, snapshot)

				err := lxd.CreateInstanceSnapshot(conn, instance, snapshot)
				gomega.Expect(err).NotTo(gomega.HaveOccurred())
			}

			for _, i := range []int{1, 0, 2} {
				ginkgo.By(fmt.Sprintf("Restoring the instance to %s and verifying its data", snapshots[i]))
				err := lxd.RestoreInstanceSnapshot(conn, instance, snapshots[i])
				gomega.Expect(err).NotTo(gomega.HaveOccurred())

				start(instance)
				gomega.Expect(fingerprintOf(instance)).To(gomega.Equal(fingerprints[i]))
			}

			ginkgo.By("Deleting snap1")
			err := lxd.DeleteInstanceSnapshot(conn, instance, "snap1")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			names, err := lxd.GetInstanceSnapshotNames(conn, instance)
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(names).To(gomega.ConsistOf("snap0", "snap2"))
		},
		ginkgo.Entry("when the instance is a container", api.InstanceTypeContainer, lxd.RemotePool),
		ginkgo.Entry("when the instance is a VM", api.InstanceTypeVM, lxd.RemotePool),
	)

	ginkgo.Context("when the snapshot operation is invalid", func() {
		ginkgo.It("rejects restoring a nonexistent snapshot", func() {
			instance := launch(api.InstanceTypeContainer, lxd.RemotePool)

			err := lxd.RestoreInstanceSnapshot(conn, instance, "nonexistent")
			gomega.Expect(err).To(gomega.HaveOccurred())
		})

		ginkgo.It("rejects creating a snapshot with a duplicate name", func() {
			instance := launch(api.InstanceTypeContainer, lxd.RemotePool)

			ginkgo.DeferCleanup(lxd.DeleteInstanceSnapshot, conn, instance, "snap0")

			err := lxd.CreateInstanceSnapshot(conn, instance, "snap0")
			gomega.Expect(err).NotTo(gomega.HaveOccurred())

			err = lxd.CreateInstanceSnapshot(conn, instance, "snap0")
			gomega.Expect(err).To(gomega.HaveOccurred())
		})
	})
})
