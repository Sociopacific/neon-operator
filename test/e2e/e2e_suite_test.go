/*
Copyright 2025.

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

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"oltp.molnett.org/neon-operator/test/fixtures"
	"oltp.molnett.org/neon-operator/test/utils"
)

var (
	// byoCluster (E2E_BYO_CLUSTER=true, set by the Makefile harness) means the suite runs against a
	// pre-existing bring-your-own Kind cluster (the dev stand): shared resources — the cluster itself,
	// the neon namespace, the stand infra, the deployed operator — are left in place on teardown.
	byoCluster = os.Getenv("E2E_BYO_CLUSTER") == "true"

	// projectImage is the name of the image which will be build and loaded
	// with the code source changes to be tested.
	projectImage = "example.com/neon-operator:v0.0.1"

	// The lifecycle gate runs on the own-build images from the pinned upstream commit by default
	// (hack/neon-build/build.sh, digests in docs/upstream-pin.md); override via env to run on other
	// refs. The compute value is a template — its single %d is the branch's PostgreSQL major.
	e2eNeonImage            = envOr("E2E_NEON_IMAGE", defaultNeonImage)
	e2eComputeImageTemplate = envOr("E2E_COMPUTE_IMAGE", defaultComputeImageTemplate)

	// Expected registry manifest digests (provenance assert). Tags are mutable: a rebuild pushed
	// over the same tag plus PullIfNotPresent node caches would otherwise keep the gate green on
	// stale binaries. The defaults (docs/upstream-pin.md) apply only while the corresponding image
	// ref is also the default; for overridden refs set E2E_*_DIGEST explicitly or the digest check
	// is skipped. Only enforced for pods whose image came through a real registry pull — sideloaded
	// (kind load) images report an import-generated imageID, not the registry digest.
	e2eNeonDigest    = digestFor(e2eNeonImage, defaultNeonImage, "E2E_NEON_DIGEST", defaultNeonDigest)
	e2eComputeDigest = digestFor(e2eComputeImageTemplate, defaultComputeImageTemplate, "E2E_COMPUTE_DIGEST",
		defaultComputeDigests[fixtures.DefaultPGVersion])

	// Per-major manifest digests of the default own-build compute images (docs/upstream-pin.md):
	// the images of the matrix differ ONLY by PG major, so a single constant cannot describe them —
	// a non-17 lifecycle run would false-RED against the v17 digest.
	defaultComputeDigests = map[int]string{
		14: "sha256:7509a518d7f94895afd1ce34a6b84f0af167cc047201bba210a708bcf5b6ced9",
		15: "sha256:15cd532e1cf01aa224dc1cd985c23d535c5f42831779d22d63ee631b0915b3a4",
		16: "sha256:2e76fb7d039280a3d19e41c0d412426ec7e36f4f41efd2411c52183f31b6199d",
		17: "sha256:6a8dc5946f40ca0cc1baece05e1fe2cfdf3953dbbf9875f8814eefe0cdf94e53",
	}

	// E2E_SIDELOAD=auto|always|never overrides the host-local-registry heuristic for deciding
	// which lifecycle images must be docker-pull + kind-load'ed into an ephemeral cluster
	// (e.g. a CI registry whose hostname the heuristic cannot classify).
	sideloadMode = envOr("E2E_SIDELOAD", "auto")
)

const (
	defaultNeonImage            = "localhost:5000/neon-storage:8f60b04"
	defaultComputeImageTemplate = "localhost:5000/neon-compute-node-v%d:8f60b04"
	defaultNeonDigest           = "sha256:dc8b9d1df446b08b4f2cde1fe6a8e888134def9e65ec1c128b8a68fc03ee0ea3"
)

func digestFor(image, defaultImage, envKey, defaultDigest string) string {
	if v := os.Getenv(envKey); v != "" {
		return v
	}
	if image == defaultImage {
		return defaultDigest
	}
	return ""
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// TestE2E runs the end-to-end (e2e) test suite for the project. These tests execute in an isolated,
// temporary environment to validate project changes with the purpose of being used in CI jobs.
// The default setup requires Kind and builds/loads the Manager Docker image locally.
func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	_, _ = fmt.Fprintf(GinkgoWriter, "Starting neon-operator-go integration test suite\n")
	RunSpecs(t, "e2e suite")
}

var _ = BeforeSuite(func() {
	By("building the operator image")
	cmd := exec.Command("make", "docker-build", fmt.Sprintf("IMG_OPERATOR=%s", projectImage))
	_, err := utils.Run(cmd)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to build the operator image")

	By("loading the operator image on Kind")
	err = utils.LoadImageToKindClusterWithName(projectImage)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to load the operator image into Kind")

	// The ephemeral cluster has no registry mirror, so localhost:5000/* refs are not pullable
	// in-cluster: sideload those from the host daemon. (The BYO stand pulls them through its
	// containerd mirror instead — see hack/stand/up.sh.) Refs on public registries are NOT
	// sideloaded — the cluster pulls them itself; `kind load` would also choke on their multi-arch
	// manifests when the host docker uses the containerd image store (missing foreign-platform
	// blobs in `docker save` output).
	if !byoCluster {
		for _, img := range []string{e2eNeonImage, lifecycleComputeImage()} {
			if !needsSideload(img) {
				continue
			}
			By("pulling and sideloading lifecycle image " + img)
			_, err := utils.Run(exec.Command("docker", "pull", img))
			Expect(err).NotTo(HaveOccurred(), "failed to pull lifecycle image %s", img)
			Expect(utils.LoadImageToKindClusterWithName(img)).To(Succeed(),
				"failed to load lifecycle image %s into Kind", img)
		}
	}
})

// needsSideload reports whether an image ref is unreachable from inside a kind cluster without a
// registry mirror: host-local registries resolve to the kind node itself in-cluster. E2E_SIDELOAD
// overrides the heuristic for registries it cannot classify (see sideloadMode).
func needsSideload(img string) bool {
	switch sideloadMode {
	case "always":
		return true
	case "never":
		return false
	default:
		return strings.HasPrefix(img, "localhost:") || strings.HasPrefix(img, "127.0.0.1:")
	}
}
