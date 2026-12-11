/*
Copyright 2026 The Volcano Authors.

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

package numatopo

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	podresv1 "k8s.io/kubelet/pkg/apis/podresources/v1"
	"volcano.sh/apis/pkg/apis/nodeinfo/v1alpha1"

	"volcano.sh/resource-exporter/pkg/args"
)

func TestReadNUMANode(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected int
	}{
		{"valid numa 0", "0\n", 0},
		{"valid numa 1", "1\n", 1},
		{"negative numa (single socket)", "-1\n", 0},
		{"valid numa 3", "3\n", 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir, err := os.MkdirTemp("", "gputopo-test")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(tmpDir)

			numaFile := filepath.Join(tmpDir, "numa_node")
			if err := os.WriteFile(numaFile, []byte(tt.content), 0644); err != nil {
				t.Fatal(err)
			}

			got := readNUMANode(tmpDir)
			if got != tt.expected {
				t.Errorf("readNUMANode() = %d, want %d", got, tt.expected)
			}
		})
	}
}

func TestReadNUMANodeMissingFile(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "gputopo-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	got := readNUMANode(tmpDir)
	if got != 0 {
		t.Errorf("readNUMANode(missing file) = %d, want 0", got)
	}
}

func TestIsNvidiaGPU(t *testing.T) {
	tests := []struct {
		name     string
		vendor   string
		class    string
		expected bool
	}{
		{"nvidia 3d controller", nvidiaPCIVendor, gpuPCIClass3D, true},
		{"nvidia vga", nvidiaPCIVendor, gpuPCIClassVGA, true},
		{"nvidia non-gpu", nvidiaPCIVendor, "0x068000", false},
		{"amd gpu", "0x1002", gpuPCIClass3D, false},
		{"intel non-gpu", "0x8086", "0x060000", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir, err := os.MkdirTemp("", "gputopo-test")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(tmpDir)

			if err := os.WriteFile(filepath.Join(tmpDir, "vendor"), []byte(tt.vendor), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tmpDir, "class"), []byte(tt.class), 0644); err != nil {
				t.Fatal(err)
			}

			got := isNvidiaGPU(tmpDir)
			if got != tt.expected {
				t.Errorf("isNvidiaGPU() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestReadDeviceModel(t *testing.T) {
	// Test with label file present
	t.Run("with label", func(t *testing.T) {
		tmpDir, err := os.MkdirTemp("", "gputopo-test")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(tmpDir)

		if err := os.WriteFile(filepath.Join(tmpDir, "label"), []byte("NVIDIA A100-SXM4-80GB"), 0644); err != nil {
			t.Fatal(err)
		}

		got := readDeviceModel(tmpDir)
		if got != "NVIDIA A100-SXM4-80GB" {
			t.Errorf("readDeviceModel() = %q, want %q", got, "NVIDIA A100-SXM4-80GB")
		}
	})

	// Test fallback to vendor:device
	t.Run("without label", func(t *testing.T) {
		tmpDir, err := os.MkdirTemp("", "gputopo-test")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(tmpDir)

		if err := os.WriteFile(filepath.Join(tmpDir, "vendor"), []byte("0x10de"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmpDir, "device"), []byte("0x20b5"), 0644); err != nil {
			t.Fatal(err)
		}

		got := readDeviceModel(tmpDir)
		if got != "0x10de:0x20b5" {
			t.Errorf("readDeviceModel() = %q, want %q", got, "0x10de:0x20b5")
		}
	})
}

func TestGPUNumaInfoInterface(t *testing.T) {
	info := NewGPUNumaInfo()

	// The scheduler looks up numares["nvidia.com/gpu"]; any other key leaves
	// the GPU hint provider with nothing to work on.
	if info.Name() != "nvidia.com/gpu" {
		t.Errorf("Name() = %q, want %q", info.Name(), "nvidia.com/gpu")
	}

	// Empty GPU list should return empty resource info
	resInfo := info.GetResourceInfoMap()
	if resInfo.Capacity != 0 {
		t.Errorf("GetResourceInfoMap().Capacity = %d, want 0", resInfo.Capacity)
	}

	// Empty GPU list should return empty topo detail
	detail := info.GetResTopoDetail()
	gpuDetail, ok := detail.(map[string]v1alpha1.GPUInfo)
	if !ok {
		t.Fatal("GetResTopoDetail() did not return map[string]v1alpha1.GPUInfo")
	}
	if len(gpuDetail) != 0 {
		t.Errorf("GetResTopoDetail() returned %d entries, want 0", len(gpuDetail))
	}
}

func TestGPUNumaInfoWithDevices(t *testing.T) {
	info := &GPUNumaInfo{
		gpuDevices: map[int]v1alpha1.GPUInfo{
			0: {NUMANodeID: 0, BusID: "0000:3b:00.0", DeviceModel: "A100"},
			1: {NUMANodeID: 0, BusID: "0000:86:00.0", DeviceModel: "A100"},
			2: {NUMANodeID: 1, BusID: "0000:af:00.0", DeviceModel: "A100"},
			3: {NUMANodeID: 1, BusID: "0000:d8:00.0", DeviceModel: "A100"},
		},
	}

	resInfo := info.GetResourceInfoMap()
	if resInfo.Capacity != 4 {
		t.Errorf("Capacity = %d, want 4", resInfo.Capacity)
	}

	detail := info.GetResTopoDetail()
	gpuDetail, ok := detail.(map[string]v1alpha1.GPUInfo)
	if !ok {
		t.Fatal("GetResTopoDetail() type assertion failed")
	}
	if len(gpuDetail) != 4 {
		t.Errorf("GPUDetail has %d entries, want 4", len(gpuDetail))
	}

	gpu0, exists := gpuDetail["0"]
	if !exists {
		t.Fatal("GPU 0 not found in detail")
	}
	if gpu0.NUMANodeID != 0 {
		t.Errorf("GPU 0 NUMANodeID = %d, want 0", gpu0.NUMANodeID)
	}
	if gpu0.BusID != "0000:3b:00.0" {
		t.Errorf("GPU 0 BusID = %q, want %q", gpu0.BusID, "0000:3b:00.0")
	}

	gpu2, exists := gpuDetail["2"]
	if !exists {
		t.Fatal("GPU 2 not found in detail")
	}
	if gpu2.NUMANodeID != 1 {
		t.Errorf("GPU 2 NUMANodeID = %d, want 1", gpu2.NUMANodeID)
	}
}

func createFakePCIDevice(t *testing.T, baseDir, bdf, vendor, class, numaNode string) {
	t.Helper()
	devDir := filepath.Join(baseDir, bdf)
	if err := os.MkdirAll(devDir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"vendor":    vendor,
		"class":     class,
		"numa_node": numaNode,
	} {
		if err := os.WriteFile(filepath.Join(devDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDiscoverGPUs_FakeSysfs(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "fake-pci")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// 4 NVIDIA GPUs across 2 NUMA nodes, plus some non-GPU devices
	createFakePCIDevice(t, tmpDir, "0000:3b:00.0", nvidiaPCIVendor, gpuPCIClass3D, "0")
	createFakePCIDevice(t, tmpDir, "0000:86:00.0", nvidiaPCIVendor, gpuPCIClass3D, "0")
	createFakePCIDevice(t, tmpDir, "0000:af:00.0", nvidiaPCIVendor, gpuPCIClass3D, "1")
	createFakePCIDevice(t, tmpDir, "0000:d8:00.0", nvidiaPCIVendor, gpuPCIClassVGA, "1")
	// Non-GPU NVIDIA device (e.g. NVSwitch bridge)
	createFakePCIDevice(t, tmpDir, "0000:00:1f.0", nvidiaPCIVendor, "0x068000", "0")
	// Intel network card
	createFakePCIDevice(t, tmpDir, "0000:01:00.0", "0x8086", "0x020000", "0")

	gpus := discoverGPUs(tmpDir)

	if len(gpus) != 4 {
		t.Fatalf("discoverGPUs() found %d GPUs, want 4", len(gpus))
	}

	// GPUs should be indexed 0-3, sorted by BDF
	// 0000:3b -> index 0, 0000:86 -> index 1, 0000:af -> index 2, 0000:d8 -> index 3
	expected := map[int]struct {
		numa int
		bdf  string
	}{
		0: {0, "0000:3b:00.0"},
		1: {0, "0000:86:00.0"},
		2: {1, "0000:af:00.0"},
		3: {1, "0000:d8:00.0"},
	}

	for idx, want := range expected {
		got, ok := gpus[idx]
		if !ok {
			t.Errorf("GPU index %d not found", idx)
			continue
		}
		if got.NUMANodeID != want.numa {
			t.Errorf("GPU %d: NUMANodeID = %d, want %d", idx, got.NUMANodeID, want.numa)
		}
		if got.BusID != want.bdf {
			t.Errorf("GPU %d: BusID = %q, want %q", idx, got.BusID, want.bdf)
		}
	}
}

func TestDiscoverGPUs_EmptyDir(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "fake-pci-empty")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	gpus := discoverGPUs(tmpDir)
	if len(gpus) != 0 {
		t.Errorf("discoverGPUs() on empty dir found %d GPUs, want 0", len(gpus))
	}
}

func TestDiscoverGPUs_MissingDir(t *testing.T) {
	gpus := discoverGPUs(filepath.Join(t.TempDir(), "does-not-exist"))
	if len(gpus) != 0 {
		t.Errorf("discoverGPUs() on a missing dir found %d GPUs, want 0", len(gpus))
	}
}

func TestGPUNumaInfoUpdate_UsesPCIDevicePath(t *testing.T) {
	tmpDir := t.TempDir()
	createFakePCIDevice(t, tmpDir, "0000:3b:00.0", nvidiaPCIVendor, gpuPCIClass3D, "0")
	createFakePCIDevice(t, tmpDir, "0000:af:00.0", nvidiaPCIVendor, gpuPCIClass3D, "1")

	stubGPUAllocations(t, nil, nil)
	opt := &args.Argument{PCIDevicePath: tmpDir, NvidiaGPUProcPath: t.TempDir()}
	info := NewGPUNumaInfo()

	updated := info.Update(opt)
	if updated == nil {
		t.Fatal("first Update() should report new topology, got nil")
	}
	got := updated.(*GPUNumaInfo)
	if len(got.gpuDevices) != 2 {
		t.Fatalf("Update() found %d GPUs under %s, want 2", len(got.gpuDevices), tmpDir)
	}
	if got.gpuDevices[1].NUMANodeID != 1 {
		t.Errorf("GPU 1 NUMANodeID = %d, want 1", got.gpuDevices[1].NUMANodeID)
	}

	// Same topology again: no change should be reported.
	if again := got.Update(opt); again != nil {
		t.Errorf("second Update() with unchanged topology should return nil, got %+v", again)
	}
}

func TestDiscoverGPUs_NoNvidiaGPUs(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "fake-pci-no-gpu")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// Intel NIC and AMD GPU, neither is NVIDIA
	createFakePCIDevice(t, tmpDir, "0000:01:00.0", "0x8086", "0x020000", "0")
	createFakePCIDevice(t, tmpDir, "0000:0a:00.0", "0x1002", gpuPCIClass3D, "0")

	gpus := discoverGPUs(tmpDir)
	if len(gpus) != 0 {
		t.Errorf("discoverGPUs() found %d GPUs, want 0", len(gpus))
	}
}

// stubGPUAllocations replaces the kubelet call for the duration of a test.
func stubGPUAllocations(t *testing.T, ids []string, err error) {
	t.Helper()
	orig := listGPUAllocations
	listGPUAllocations = func() ([]string, error) { return ids, err }
	t.Cleanup(func() { listGPUAllocations = orig })
}

// createFakeGPUProc writes a driver information file the way the NVIDIA
// driver lays out /proc/driver/nvidia/gpus/<bdf>/information.
func createFakeGPUProc(t *testing.T, dir, bdf, uuid string, minor int) {
	t.Helper()
	gpuDir := filepath.Join(dir, bdf)
	if err := os.MkdirAll(gpuDir, 0o755); err != nil {
		t.Fatal(err)
	}
	info := "Model: \t\t NVIDIA A100-SXM4-80GB\n" +
		"IRQ:   \t\t 123\n" +
		"GPU UUID: \t " + uuid + "\n" +
		"Video BIOS: \t 92.00.45.00.03\n" +
		"Bus Type: \t PCIe\n" +
		"Bus Location: \t " + bdf + "\n" +
		"Device Minor: \t " + strconv.Itoa(minor) + "\n" +
		"GPU Excluded:\t No\n"
	if err := os.WriteFile(filepath.Join(gpuDir, "information"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseGPUInformation(t *testing.T) {
	dir := t.TempDir()
	createFakeGPUProc(t, dir, "0000:3b:00.0", "GPU-6dd0ed9d-0000", 6)
	data, err := os.ReadFile(filepath.Join(dir, "0000:3b:00.0", "information"))
	if err != nil {
		t.Fatal(err)
	}
	got := parseGPUInformation(string(data))
	if got.uuid != "GPU-6dd0ed9d-0000" || got.minor != 6 {
		t.Errorf("parseGPUInformation() = %+v, want uuid GPU-6dd0ed9d-0000 minor 6", got)
	}

	if empty := parseGPUInformation("Model: something\n"); empty.uuid != "" || empty.minor != -1 {
		t.Errorf("missing fields = %+v, want empty uuid and minor -1", empty)
	}
}

func TestNormalizeDeviceID(t *testing.T) {
	for in, want := range map[string]string{
		"GPU-aaa":        "GPU-aaa",
		"GPU-aaa::3":     "GPU-aaa", // NVIDIA time-slicing or MPS replica
		"nvidia0":        "nvidia0",
		"nvidia2/vgpu11": "nvidia2", // GKE time-sharing
		"nvidia2/gi1":    "nvidia2/gi1",
	} {
		if got := normalizeDeviceID(in); got != want {
			t.Errorf("normalizeDeviceID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsGPUResource(t *testing.T) {
	for name, want := range map[string]bool{
		"nvidia.com/gpu":         true,
		"nvidia.com/gpu.shared":  true,
		"nvidia.com/mig-1g.10gb": false,
		"nvidia.com/gpux":        false,
		"amd.com/gpu":            false,
	} {
		if got := isGPUResource(name); got != want {
			t.Errorf("isGPUResource(%q) = %v, want %v", name, got, want)
		}
	}
}

// eightGPUNode reproduces the node from volcano-sh/volcano#4998: 8 GPUs, BDF
// order 0-7, but the driver's minor numbers and the device plugin's order
// don't follow BDF order.
func eightGPUNode(t *testing.T) (*args.Argument, []string) {
	t.Helper()
	pci, proc := t.TempDir(), t.TempDir()
	bdfs := []string{
		"0002:00:01.0", "0002:00:02.0", "0002:00:03.0", "0002:00:04.0",
		"0003:00:01.0", "0003:00:02.0", "0003:00:03.0", "0003:00:04.0",
	}
	uuids := make([]string, len(bdfs))
	for i, bdf := range bdfs {
		numa := "0"
		if i >= 4 {
			numa = "1"
		}
		createFakePCIDevice(t, pci, bdf, nvidiaPCIVendor, gpuPCIClass3D, numa)
		uuids[i] = "GPU-uuid-" + strconv.Itoa(i)
		// Minor numbers reversed relative to BDF order.
		createFakeGPUProc(t, proc, bdf, uuids[i], 7-i)
	}
	return &args.Argument{PCIDevicePath: pci, NvidiaGPUProcPath: proc}, uuids
}

func TestUpdate_AllocationsByUUID(t *testing.T) {
	opt, uuids := eightGPUNode(t)
	// A pod holding GPUs 0-3 (all NUMA 0), listed in an arbitrary order and
	// with a time-slicing suffix on one of them.
	stubGPUAllocations(t, []string{uuids[2], uuids[0] + "::1", uuids[3], uuids[1]}, nil)

	got := NewGPUNumaInfo().Update(opt).(*GPUNumaInfo)
	if alloc := got.GetResourceInfoMap().Allocatable; alloc != "4,5,6,7" {
		t.Errorf("Allocatable = %q, want 4,5,6,7", alloc)
	}
}

func TestUpdate_AllocationsByGKEMinor(t *testing.T) {
	opt, _ := eightGPUNode(t)
	// Minors are reversed, so nvidia7 is GPU 0 and nvidia4 is GPU 3.
	stubGPUAllocations(t, []string{"nvidia7", "nvidia6/vgpu0", "nvidia6/vgpu1", "nvidia4"}, nil)

	got := NewGPUNumaInfo().Update(opt).(*GPUNumaInfo)
	if alloc := got.GetResourceInfoMap().Allocatable; alloc != "2,4,5,6,7" {
		t.Errorf("Allocatable = %q, want 2,4,5,6,7", alloc)
	}
}

func TestUpdate_UnknownIDsIgnored(t *testing.T) {
	opt, _ := eightGPUNode(t)
	// A MIG instance UUID can't be placed without NVML; it must not mark
	// some other GPU as used.
	stubGPUAllocations(t, []string{"MIG-1234", "GPU-not-on-this-node"}, nil)

	got := NewGPUNumaInfo().Update(opt).(*GPUNumaInfo)
	if alloc := got.GetResourceInfoMap().Allocatable; alloc != "0,1,2,3,4,5,6,7" {
		t.Errorf("Allocatable = %q, want every GPU free", alloc)
	}
}

func TestUpdate_FreedGPUsReported(t *testing.T) {
	opt, uuids := eightGPUNode(t)
	stubGPUAllocations(t, []string{uuids[0]}, nil)
	first := NewGPUNumaInfo().Update(opt).(*GPUNumaInfo)

	// The pod is deleted: the kubelet stops listing its GPU right away, unlike
	// the checkpoint file, so the change must be reported.
	stubGPUAllocations(t, nil, nil)
	second := first.Update(opt)
	if second == nil {
		t.Fatal("Update() after the pod left returned nil, want the freed GPU reported")
	}
	if alloc := second.(*GPUNumaInfo).GetResourceInfoMap().Allocatable; alloc != "0,1,2,3,4,5,6,7" {
		t.Errorf("Allocatable = %q, want every GPU free", alloc)
	}
}

func TestUpdate_KubeletErrorKeepsLastAllocations(t *testing.T) {
	opt, uuids := eightGPUNode(t)
	stubGPUAllocations(t, []string{uuids[0], uuids[1]}, nil)
	first := NewGPUNumaInfo().Update(opt).(*GPUNumaInfo)

	// Reporting every GPU as free while the kubelet is unreachable would let
	// the scheduler place pods on GPUs that are in use.
	stubGPUAllocations(t, nil, errors.New("connection refused"))
	if again := first.Update(opt); again != nil {
		t.Errorf("Update() during a kubelet error = %+v, want nil (no change)", again)
	}
}

func TestUpdate_NoDriverInformation(t *testing.T) {
	opt, uuids := eightGPUNode(t)
	opt.NvidiaGPUProcPath = filepath.Join(t.TempDir(), "missing")
	stubGPUAllocations(t, []string{uuids[0]}, nil)

	got := NewGPUNumaInfo().Update(opt).(*GPUNumaInfo)
	if len(got.gpuDevices) != 8 {
		t.Errorf("found %d GPUs, want 8: topology must still be reported", len(got.gpuDevices))
	}
}

func TestGetResourceInfoMap_WithAllocated(t *testing.T) {
	info := &GPUNumaInfo{
		gpuDevices: map[int]v1alpha1.GPUInfo{
			0: {NUMANodeID: 0},
			1: {NUMANodeID: 0},
			2: {NUMANodeID: 1},
			3: {NUMANodeID: 1},
		},
		allocatedGPUs: map[int]bool{
			0: true,
			2: true,
		},
	}

	resInfo := info.GetResourceInfoMap()
	if resInfo.Capacity != 4 {
		t.Errorf("Capacity = %d, want 4", resInfo.Capacity)
	}
	if resInfo.Allocatable != "1,3" {
		t.Errorf("Allocatable = %q, want %q", resInfo.Allocatable, "1,3")
	}
}

func TestGetResourceInfoMap_NoneAllocated(t *testing.T) {
	info := &GPUNumaInfo{
		gpuDevices: map[int]v1alpha1.GPUInfo{
			0: {NUMANodeID: 0},
			1: {NUMANodeID: 1},
		},
		allocatedGPUs: map[int]bool{},
	}

	resInfo := info.GetResourceInfoMap()
	if resInfo.Capacity != 2 {
		t.Errorf("Capacity = %d, want 2", resInfo.Capacity)
	}
	if resInfo.Allocatable != "0,1" {
		t.Errorf("Allocatable = %q, want %q", resInfo.Allocatable, "0,1")
	}
}

func TestGetResourceInfoMap_AllAllocated(t *testing.T) {
	info := &GPUNumaInfo{
		gpuDevices: map[int]v1alpha1.GPUInfo{
			0: {NUMANodeID: 0},
			1: {NUMANodeID: 1},
		},
		allocatedGPUs: map[int]bool{
			0: true,
			1: true,
		},
	}

	resInfo := info.GetResourceInfoMap()
	if resInfo.Capacity != 2 {
		t.Errorf("Capacity = %d, want 2", resInfo.Capacity)
	}
	if resInfo.Allocatable != "" {
		t.Errorf("Allocatable = %q, want empty", resInfo.Allocatable)
	}
}

func TestListGPUAllocations(t *testing.T) {
	orig := client
	t.Cleanup(func() { client = orig })
	client = &fakePodResourcesClient{resp: &podresv1.ListPodResourcesResponse{
		PodResources: []*podresv1.PodResources{{
			Name: "vllm-0", Namespace: "ml",
			Containers: []*podresv1.ContainerResources{{
				Name: "server",
				Devices: []*podresv1.ContainerDevices{
					{ResourceName: "nvidia.com/gpu", DeviceIds: []string{"GPU-a", "GPU-b"}},
					{ResourceName: "nvidia.com/gpu.shared", DeviceIds: []string{"GPU-c::2"}},
					{ResourceName: "nvidia.com/mig-1g.10gb", DeviceIds: []string{"MIG-x"}},
					{ResourceName: "example.com/nic", DeviceIds: []string{"eth1"}},
				},
			}},
		}},
	}}

	got, err := listGPUAllocations()
	if err != nil {
		t.Fatalf("listGPUAllocations() error = %v", err)
	}
	want := []string{"GPU-a", "GPU-b", "GPU-c::2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("listGPUAllocations() = %v, want %v", got, want)
	}

	client = nil
	if _, err := listGPUAllocations(); err == nil {
		t.Error("listGPUAllocations() with no client: expected an error")
	}
}
