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
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"k8s.io/klog/v2"
	podresv1 "k8s.io/kubelet/pkg/apis/podresources/v1"

	"volcano.sh/apis/pkg/apis/nodeinfo/v1alpha1"

	"volcano.sh/resource-exporter/pkg/args"
)

const (
	gpuPCIClassVGA  = "0x030000" // VGA-compatible controller
	gpuPCIClass3D   = "0x030200" // 3D controller (e.g. A100, H100)
	nvidiaPCIVendor = "0x10de"
)

// nvidiaGPUResourceName is both the extended resource the scheduler's GPU hint
// provider looks up and the key this exporter writes into numares, so the two
// must match.
const nvidiaGPUResourceName = "nvidia.com/gpu"

// GPUNumaInfo is the object to maintain the gpu information
type GPUNumaInfo struct {
	gpuDevices    map[int]v1alpha1.GPUInfo
	allocatedGPUs map[int]bool
}

// NewGPUNumaInfo init GPUNumaInfo struct object
func NewGPUNumaInfo() *GPUNumaInfo {
	return &GPUNumaInfo{
		gpuDevices:    make(map[int]v1alpha1.GPUInfo),
		allocatedGPUs: make(map[int]bool),
	}
}

// Name return function name
func (info *GPUNumaInfo) Name() string {
	return nvidiaGPUResourceName
}

// Update returns the latest gpu numa info
// if data is changed , return the latest , otherwise nil
func (info *GPUNumaInfo) Update(opt *args.Argument) NumaInfo {
	pciPath := opt.PCIDevicePath
	if pciPath == "" {
		pciPath = args.DefaultPCIDevicePath
	}

	procPath := opt.NvidiaGPUProcPath
	if procPath == "" {
		procPath = args.DefaultNvidiaGPUProcPath
	}

	newInfo := NewGPUNumaInfo()
	newInfo.gpuDevices = discoverGPUs(pciPath)
	if len(newInfo.gpuDevices) > 0 {
		ids := deviceIDIndex(newInfo.gpuDevices, readGPUIdentities(procPath))
		allocs, err := listGPUAllocations()
		if err != nil {
			// Keep the last known allocations rather than reporting every
			// GPU as free, which would invite the scheduler to overcommit.
			klog.Errorf("Failed to read GPU allocations from the PodResources API: %v", err)
			newInfo.allocatedGPUs = info.allocatedGPUs
		} else {
			newInfo.allocatedGPUs = allocatedGPUs(allocs, ids)
		}
	}

	if !reflect.DeepEqual(newInfo.gpuDevices, info.gpuDevices) ||
		!reflect.DeepEqual(newInfo.allocatedGPUs, info.allocatedGPUs) {
		klog.Infof("GPU topology changed: %d NVIDIA GPU(s), %d allocated",
			len(newInfo.gpuDevices), len(newInfo.allocatedGPUs))
		return newInfo
	}

	return nil
}

// GetResourceInfoMap return the gpu topology info
func (info *GPUNumaInfo) GetResourceInfoMap() v1alpha1.ResourceInfo {
	count := len(info.gpuDevices)
	indices := make([]int, 0, count)
	for idx := range info.gpuDevices {
		if !info.allocatedGPUs[idx] {
			indices = append(indices, idx)
		}
	}
	sort.Ints(indices)

	parts := make([]string, 0, len(indices))
	for _, idx := range indices {
		parts = append(parts, strconv.Itoa(idx))
	}

	return v1alpha1.ResourceInfo{
		Allocatable: strings.Join(parts, ","),
		Capacity:    count,
	}
}

// GetResTopoDetail return the gpu capability topology info
func (info *GPUNumaInfo) GetResTopoDetail() interface{} {
	gpuDetail := make(map[string]v1alpha1.GPUInfo, len(info.gpuDevices))
	for idx, gpuInfo := range info.gpuDevices {
		gpuDetail[strconv.Itoa(idx)] = gpuInfo
	}
	return gpuDetail
}

// GetPodAllocations returns nil; GPU topology discovery does not track
// per-pod allocations, which are a CPU manager concern.
func (info *GPUNumaInfo) GetPodAllocations() []v1alpha1.PodAllocation {
	return nil
}

// discoverGPUs scans a sysfs PCI device directory (normally
// /sys/bus/pci/devices, or the host's copy mounted into the container) and
// returns the NVIDIA GPUs found, indexed in BDF order.
func discoverGPUs(pciDevicesPath string) map[int]v1alpha1.GPUInfo {
	gpuDevices := make(map[int]v1alpha1.GPUInfo)

	entries, err := os.ReadDir(pciDevicesPath)
	if err != nil {
		klog.Errorf("Failed to read PCI devices directory %s: %v", pciDevicesPath, err)
		return gpuDevices
	}

	// Sort by BDF for stable GPU indexing across reboots.
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	gpuIndex := 0
	for _, entry := range entries {
		bdf := entry.Name()
		devicePath := filepath.Join(pciDevicesPath, bdf)

		if !isNvidiaGPU(devicePath) {
			continue
		}

		numaNode := readNUMANode(devicePath)
		deviceModel := readDeviceModel(devicePath)

		gpuDevices[gpuIndex] = v1alpha1.GPUInfo{
			NUMANodeID:  numaNode,
			BusID:       bdf,
			DeviceModel: deviceModel,
		}

		klog.V(4).Infof("Discovered GPU %d: BDF=%s NUMA=%d Model=%s", gpuIndex, bdf, numaNode, deviceModel)
		gpuIndex++
	}

	klog.V(4).Infof("Discovered %d NVIDIA GPU(s) under %s", len(gpuDevices), pciDevicesPath)
	return gpuDevices
}

func isNvidiaGPU(devicePath string) bool {
	vendor := readSysfsString(filepath.Join(devicePath, "vendor"))
	if vendor != nvidiaPCIVendor {
		return false
	}

	class := readSysfsString(filepath.Join(devicePath, "class"))
	return class == gpuPCIClassVGA || class == gpuPCIClass3D
}

func readNUMANode(devicePath string) int {
	numaPath := filepath.Join(devicePath, "numa_node")
	data, err := os.ReadFile(numaPath)
	if err != nil {
		klog.V(4).Infof("Failed to read numa_node for %s, defaulting to 0: %v", devicePath, err)
		return 0
	}

	val, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		klog.V(4).Infof("Failed to parse numa_node for %s, defaulting to 0: %v", devicePath, err)
		return 0
	}

	if val < 0 {
		return 0
	}

	return val
}

func readDeviceModel(devicePath string) string {
	label := readSysfsString(filepath.Join(devicePath, "label"))
	if label != "" {
		return label
	}

	vendor := readSysfsString(filepath.Join(devicePath, "vendor"))
	device := readSysfsString(filepath.Join(devicePath, "device"))
	if vendor != "" && device != "" {
		return fmt.Sprintf("%s:%s", vendor, device)
	}

	return "unknown"
}

func readSysfsString(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// gpuIdentity is what the NVIDIA driver reports for one GPU in
// /proc/driver/nvidia/gpus/<bdf>/information.
type gpuIdentity struct {
	uuid  string
	minor int
}

// readGPUIdentities maps each GPU's PCI address (BDF) to its UUID and device
// minor number. Device plugins name GPUs by one of the two, never by the
// BDF-sorted index this exporter reports, so this is the link between them.
func readGPUIdentities(procPath string) map[string]gpuIdentity {
	ids := make(map[string]gpuIdentity)
	entries, err := os.ReadDir(procPath)
	if err != nil {
		klog.Warningf("Can't read %s, so GPU allocations can't be matched to GPUs: %v", procPath, err)
		return ids
	}
	for _, entry := range entries {
		bdf := strings.ToLower(entry.Name())
		data, err := os.ReadFile(filepath.Join(procPath, entry.Name(), "information"))
		if err != nil {
			klog.V(4).Infof("Failed to read GPU information for %s: %v", bdf, err)
			continue
		}
		id := parseGPUInformation(string(data))
		if id.uuid == "" && id.minor < 0 {
			continue
		}
		ids[bdf] = id
	}
	return ids
}

// parseGPUInformation reads the "GPU UUID" and "Device Minor" lines of a
// driver information file. Missing fields come back as "" and -1.
func parseGPUInformation(text string) gpuIdentity {
	id := gpuIdentity{minor: -1}
	for _, line := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "GPU UUID":
			id.uuid = value
		case "Device Minor":
			if n, err := strconv.Atoi(value); err == nil {
				id.minor = n
			}
		}
	}
	return id
}

// deviceIDIndex maps every device ID a device plugin may report for a GPU to
// that GPU's index:
//   - NVIDIA k8s-device-plugin and GPU Operator: the GPU UUID
//   - GKE's built-in plugin: "nvidia<minor>"
func deviceIDIndex(gpus map[int]v1alpha1.GPUInfo, ids map[string]gpuIdentity) map[string]int {
	index := make(map[string]int, len(gpus)*2)
	for idx, gpu := range gpus {
		id, ok := ids[strings.ToLower(gpu.BusID)]
		if !ok {
			klog.V(4).Infof("No driver information for GPU %d (%s); its allocation can't be tracked", idx, gpu.BusID)
			continue
		}
		if id.uuid != "" {
			index[id.uuid] = idx
		}
		if id.minor >= 0 {
			index[fmt.Sprintf("nvidia%d", id.minor)] = idx
		}
	}
	return index
}

// gkeSharedSuffix matches the "/vgpu<N>" GKE adds to time-shared GPUs.
var gkeSharedSuffix = regexp.MustCompile(`/vgpu[0-9]+$`)

// normalizeDeviceID strips the suffixes device plugins add when one GPU is
// shared, so every replica points at the same physical GPU:
//   - NVIDIA time-slicing and MPS: "<uuid>::<replica>"
//   - GKE time-sharing: "nvidia<minor>/vgpu<N>"
func normalizeDeviceID(id string) string {
	if i := strings.Index(id, "::"); i >= 0 {
		id = id[:i]
	}
	return gkeSharedSuffix.ReplaceAllString(id, "")
}

// isGPUResource reports whether a device plugin resource hands out whole or
// shared NVIDIA GPUs: nvidia.com/gpu, or nvidia.com/gpu.shared when the
// plugin renames shared GPUs. MIG resources (nvidia.com/mig-*) are separate.
func isGPUResource(name string) bool {
	return name == nvidiaGPUResourceName || strings.HasPrefix(name, nvidiaGPUResourceName+".")
}

// listGPUAllocations returns the GPU device IDs assigned to running
// containers. It is a variable so tests can replace the kubelet call.
var listGPUAllocations = func() ([]string, error) {
	if client == nil {
		return nil, fmt.Errorf("PodResourcesListerClient is not initialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := client.List(ctx, &podresv1.ListPodResourcesRequest{})
	if err != nil {
		return nil, fmt.Errorf("failed to list pod resources: %w", err)
	}
	var ids []string
	for _, pod := range resp.GetPodResources() {
		for _, container := range pod.GetContainers() {
			for _, dev := range container.GetDevices() {
				if isGPUResource(dev.GetResourceName()) {
					ids = append(ids, dev.GetDeviceIds()...)
				}
			}
		}
	}
	return ids, nil
}

// allocatedGPUs turns allocated device IDs into the set of GPU indices in use.
// IDs it can't place, such as MIG instance UUIDs, are logged and skipped.
func allocatedGPUs(deviceIDs []string, index map[string]int) map[int]bool {
	allocated := make(map[int]bool)
	unplaced := 0
	for _, raw := range deviceIDs {
		idx, ok := index[normalizeDeviceID(raw)]
		if !ok {
			unplaced++
			klog.V(4).Infof("Allocated GPU device %q doesn't match any discovered GPU", raw)
			continue
		}
		allocated[idx] = true
	}
	klog.V(4).Infof("GPU allocation: %d GPUs in use, %d device IDs not matched", len(allocated), unplaced)
	return allocated
}
