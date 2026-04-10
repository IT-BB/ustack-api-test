package vm

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"git.ucloudadmin.com/taishan/ustack-api-test/test/e2e/framework"
)

// ---------------------------------------------------------------------------
// Response types for resource discovery & VM lifecycle
// ---------------------------------------------------------------------------

// DescribeVPCResponse represents the response of DescribeVPC.
type DescribeVPCResponse struct {
	framework.BaseResponse
	TotalCount int       `json:"TotalCount"`
	Infos      []VPCInfo `json:"Infos"`
}

// VPCInfo holds VPC detail with its subnets.
type VPCInfo struct {
	VPCID       string       `json:"VPCID"`
	Name        string       `json:"Name"`
	State       string       `json:"State"`
	SubnetInfos []SubnetInfo `json:"SubnetInfos"`
}

// SubnetInfo holds basic subnet fields.
type SubnetInfo struct {
	SubnetID string `json:"SubnetID"`
	Name     string `json:"Name"`
	State    string `json:"State"`
	Network  string `json:"Network"`
}

// DescribeVMSetResponse represents the response of DescribeVMSet.
type DescribeVMSetResponse struct {
	framework.BaseResponse
	TotalCount int       `json:"TotalCount"`
	Infos      []SetInfo `json:"Infos"`
}

// SetInfo holds compute-cluster fields we care about.
type SetInfo struct {
	SetID           string             `json:"SetID"`
	SetType         string             `json:"SetType"`
	SetArch         string             `json:"SetArch"`
	CPUAllocable    int                `json:"CPUAllocable"`
	MemoryAllocable int                `json:"MemoryAllocable"`
	StorageClassList []StorageClassItem `json:"StorageClassList"`
}

// StorageClassItem links a compute cluster to a storage cluster.
type StorageClassItem struct {
	StorageSetID   string `json:"StorageSetID"`
	StorageSetType string `json:"StorageSetType"`
}

// DescribeSegmentResponse represents the response of DescribeSegment.
type DescribeSegmentResponse struct {
	framework.BaseResponse
	TotalCount int           `json:"TotalCount"`
	Infos      []SegmentInfo `json:"Infos"`
}

// SegmentInfo holds external-network segment fields.
type SegmentInfo struct {
	SegmentID string `json:"SegmentID"`
	Name      string `json:"Name"`
	IPVersion string `json:"IPVersion"`
}

// DescribeImageResponse represents the response of DescribeImage.
type DescribeImageResponse struct {
	framework.BaseResponse
	TotalCount int         `json:"TotalCount"`
	Infos      []ImageInfo `json:"Infos"`
}

// ImageInfo holds basic image fields.
type ImageInfo struct {
	ImageID        string `json:"ImageID"`
	ImageName      string `json:"ImageName"`
	OSType         string `json:"OSType"`
	OSName         string `json:"OSName"`
	OSDistribution string `json:"OSDistribution"`
	ImageType      string `json:"ImageType"`
	ImageStatus    string `json:"ImageStatus"`
	SetArch        string `json:"SetArch"`
}

// CreateVMResponse represents the response of CreateVMInstance.
type CreateVMResponse struct {
	framework.BaseResponse
	VMID   string `json:"VMID"`
	DiskID string `json:"DiskID"`
	EIPID  string `json:"EIPID"`
}

// DescribeVMResponse represents the response of DescribeVMInstance.
type DescribeVMResponse struct {
	framework.BaseResponse
	TotalCount int      `json:"TotalCount"`
	Infos      []VMInfo `json:"Infos"`
}

// VMInfo holds a subset of VM fields used by this test.
type VMInfo struct {
	VMID    string `json:"VMID"`
	Name    string `json:"Name"`
	State   string `json:"State"`
	CPU     int    `json:"CPU"`
	Memory  int    `json:"Memory"`
	ImageID string `json:"ImageID"`
	VPCID   string `json:"VPCID"`
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// waitForVMState polls DescribeVMInstance until the VM reaches one of the
// desired states or the timeout expires.
func waitForVMState(ctx context.Context, client *framework.Client, vmID string, desiredStates []string, timeout time.Duration) string {
	GinkgoHelper()

	deadline := time.Now().Add(timeout)
	stateSet := make(map[string]bool, len(desiredStates))
	for _, s := range desiredStates {
		stateSet[s] = true
	}

	var lastState string
	for time.Now().Before(deadline) {
		var resp DescribeVMResponse
		err := client.Do(ctx, "DescribeVMInstance", map[string]interface{}{
			"VMIDs": []string{vmID},
		}, &resp)
		Expect(err).NotTo(HaveOccurred(), "DescribeVMInstance failed during polling")

		if len(resp.Infos) > 0 {
			lastState = resp.Infos[0].State
			GinkgoWriter.Printf("[POLL] VM %s State=%s\n", vmID, lastState)
			if stateSet[lastState] {
				return lastState
			}
		}
		time.Sleep(5 * time.Second)
	}

	Fail(fmt.Sprintf("VM %s did not reach desired state %v within %v (last state: %s)", vmID, desiredStates, timeout, lastState))
	return ""
}

// waitForVMDisappear polls DescribeVMInstance until the VM is no longer
// returned in normal listing (moved to recycle bin) or the timeout expires.
func waitForVMDisappear(ctx context.Context, client *framework.Client, vmID string, timeout time.Duration) {
	GinkgoHelper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var resp DescribeVMResponse
		err := client.Do(ctx, "DescribeVMInstance", map[string]interface{}{
			"VMIDs": []string{vmID},
		}, &resp)
		Expect(err).NotTo(HaveOccurred(), "DescribeVMInstance failed during delete polling")

		found := false
		for _, vm := range resp.Infos {
			if vm.VMID == vmID && vm.State != "Deleting" {
				found = true
				break
			}
		}
		if !found {
			GinkgoWriter.Printf("[POLL] VM %s disappeared from listing or is Deleting\n", vmID)
			return
		}
		GinkgoWriter.Printf("[POLL] VM %s still present (State=%s), waiting...\n", vmID, resp.Infos[0].State)
		time.Sleep(5 * time.Second)
	}

	Fail(fmt.Sprintf("VM %s did not disappear within %v after deletion", vmID, timeout))
}

// ---------------------------------------------------------------------------
// Test Spec
// ---------------------------------------------------------------------------

var _ = Describe("VM Regression Tests", Label("Feature:VM", "Tier:Regression"), Ordered, func() {

	var (
		client *framework.Client
		cfg    *framework.Config
		ctx    context.Context

		// Prerequisites discovered at runtime
		vpcID           string
		subnetID        string
		vmType          string // compute cluster SetType
		bootDiskSetType string // storage cluster SetType
		operatorName    string // segment ID
		imageID         string

		// Created resource
		vmID   string
		vmName string
	)

	BeforeAll(func() {
		cfg = framework.LoadConfig()
		Expect(cfg.IsReady()).To(BeTrue(), "Environment not configured – set USTACK_API_BASE_URL, USTACK_API_PUBLIC_KEY, USTACK_API_PRIVATE_KEY")
		client = framework.NewClient(cfg)
		ctx = context.Background()

		By("Discovering VPC and Subnet")
		var vpcResp DescribeVPCResponse
		err := client.Do(ctx, "DescribeVPC", map[string]interface{}{
			"Limit": 100,
		}, &vpcResp)
		Expect(err).NotTo(HaveOccurred(), "DescribeVPC failed")
		Expect(vpcResp.RetCode).To(Equal(0), "DescribeVPC returned non-zero RetCode: %s", vpcResp.Message)
		Expect(vpcResp.Infos).NotTo(BeEmpty(), "No VPC available")

		// Pick the first VPC that has at least one available subnet
		for _, vpc := range vpcResp.Infos {
			if vpc.State != "Available" {
				continue
			}
			for _, sn := range vpc.SubnetInfos {
				if sn.State == "Available" {
					vpcID = vpc.VPCID
					subnetID = sn.SubnetID
					break
				}
			}
			if vpcID != "" {
				break
			}
		}
		Expect(vpcID).NotTo(BeEmpty(), "No available VPC with a subnet found")
		Expect(subnetID).NotTo(BeEmpty(), "No available subnet found")
		GinkgoWriter.Printf("[SETUP] Using VPC=%s  Subnet=%s\n", vpcID, subnetID)

		By("Discovering compute cluster (VMSet)")
		var setResp DescribeVMSetResponse
		err = client.Do(ctx, "DescribeVMSet", map[string]interface{}{
			"Limit": 100,
		}, &setResp)
		Expect(err).NotTo(HaveOccurred(), "DescribeVMSet failed")
		Expect(setResp.RetCode).To(Equal(0), "DescribeVMSet returned non-zero RetCode: %s", setResp.Message)
		Expect(setResp.Infos).NotTo(BeEmpty(), "No compute cluster available")

		// Pick the first cluster that has allocable CPU >= 1 and Memory >= 1024 and has a storage class
		for _, s := range setResp.Infos {
			if s.CPUAllocable >= 1 && s.MemoryAllocable >= 1024 && len(s.StorageClassList) > 0 {
				vmType = s.SetType
				bootDiskSetType = s.StorageClassList[0].StorageSetType
				break
			}
		}
		Expect(vmType).NotTo(BeEmpty(), "No compute cluster with sufficient allocable resources")
		Expect(bootDiskSetType).NotTo(BeEmpty(), "No storage cluster linked to the compute cluster")
		GinkgoWriter.Printf("[SETUP] Using VMType=%s  BootDiskSetType=%s\n", vmType, bootDiskSetType)

		By("Discovering external-network segment (OperatorName)")
		var segResp DescribeSegmentResponse
		err = client.Do(ctx, "DescribeSegment", map[string]interface{}{
			"Limit": 100,
		}, &segResp)
		Expect(err).NotTo(HaveOccurred(), "DescribeSegment failed")
		Expect(segResp.RetCode).To(Equal(0), "DescribeSegment returned non-zero RetCode: %s", segResp.Message)
		Expect(segResp.Infos).NotTo(BeEmpty(), "No segment (external network line) available")

		// Prefer an IPv4 segment
		for _, seg := range segResp.Infos {
			if seg.IPVersion == "IPv4" {
				operatorName = seg.SegmentID
				break
			}
		}
		if operatorName == "" {
			operatorName = segResp.Infos[0].SegmentID
		}
		GinkgoWriter.Printf("[SETUP] Using OperatorName(Segment)=%s\n", operatorName)

		By("Discovering a base image (prefer CentOS 7.4)")
		var imgResp DescribeImageResponse
		err = client.Do(ctx, "DescribeImage", map[string]interface{}{
			"ImageType": "Base",
			"Limit":     100,
		}, &imgResp)
		Expect(err).NotTo(HaveOccurred(), "DescribeImage failed")
		Expect(imgResp.RetCode).To(Equal(0), "DescribeImage returned non-zero RetCode: %s", imgResp.Message)
		Expect(imgResp.Infos).NotTo(BeEmpty(), "No base image available")

		// Try to find CentOS 7.4 first, then fall back to any available image
		for _, img := range imgResp.Infos {
			if img.OSName == "CentOS 7.4" && img.ImageStatus == "Available" {
				imageID = img.ImageID
				break
			}
		}
		if imageID == "" {
			// Fall back: pick the first available qcow2 base image
			for _, img := range imgResp.Infos {
				if img.ImageStatus == "Available" {
					imageID = img.ImageID
					break
				}
			}
		}
		Expect(imageID).NotTo(BeEmpty(), "No available base image found")
		GinkgoWriter.Printf("[SETUP] Using ImageID=%s\n", imageID)
	})

	// ------------------------------------------------------------------
	// Regression: Create → Verify Running → Delete
	// ------------------------------------------------------------------

	It("should create a VM, verify it reaches Running state, and delete it successfully", func() {
		By("Step 1: Creating a VM with minimal required parameters")
		vmName = framework.RandomName("e2e-reg-vm")

		createPayload := map[string]interface{}{
			"Name":            vmName,
			"VMType":          vmType,
			"CPU":             1,
			"Memory":          1024,
			"ImageID":         imageID,
			"BootDiskSetType": bootDiskSetType,
			"BootDiskSpace":   40,
			"VPCID":           vpcID,
			"SubnetID":        subnetID,
			"OperatorName":    operatorName,
			"IPVersion":       "IPv4",
			"Bandwidth":       1,
			"ChargeType":      "Dynamic",
			"Quantity":        1,
			"Password":        "Test@e2e123",
			"TagKeyValuePairs": framework.EncodeTags(map[string]string{
				"env": "e2e-test",
			}),
		}

		var createResp CreateVMResponse
		err := client.Do(ctx, "CreateVMInstance", createPayload, &createResp)
		Expect(err).NotTo(HaveOccurred(), "CreateVMInstance request failed")
		Expect(createResp.RetCode).To(Equal(0), "CreateVMInstance returned error: %s", createResp.Message)
		Expect(createResp.VMID).NotTo(BeEmpty(), "CreateVMInstance returned empty VMID")

		vmID = createResp.VMID
		GinkgoWriter.Printf("[CREATE] VM created: VMID=%s Name=%s\n", vmID, vmName)

		By("Step 2: Polling until VM reaches Running state (timeout 300s)")
		finalState := waitForVMState(ctx, client, vmID, []string{"Running"}, 300*time.Second)
		Expect(finalState).To(Equal("Running"), "VM did not reach Running state")
		GinkgoWriter.Printf("[VERIFY] VM %s is Running\n", vmID)

		By("Step 3: Verifying VM details via DescribeVMInstance")
		var descResp DescribeVMResponse
		err = client.Do(ctx, "DescribeVMInstance", map[string]interface{}{
			"VMIDs": []string{vmID},
		}, &descResp)
		Expect(err).NotTo(HaveOccurred(), "DescribeVMInstance failed")
		Expect(descResp.RetCode).To(Equal(0), "DescribeVMInstance returned error: %s", descResp.Message)
		Expect(descResp.Infos).To(HaveLen(1), "Expected exactly 1 VM in describe response")

		vm := descResp.Infos[0]
		Expect(vm.VMID).To(Equal(vmID))
		Expect(vm.Name).To(Equal(vmName))
		Expect(vm.State).To(Equal("Running"))
		Expect(vm.CPU).To(Equal(1))
		Expect(vm.Memory).To(Equal(1024))
		Expect(vm.ImageID).NotTo(BeEmpty())
		Expect(vm.VPCID).To(Equal(vpcID))
		GinkgoWriter.Printf("[VERIFY] VM details confirmed: Name=%s CPU=%d Memory=%d State=%s\n",
			vm.Name, vm.CPU, vm.Memory, vm.State)

		By("Step 4: Deleting the VM")
		var deleteResp framework.GenericResponse
		err = client.Do(ctx, "DeleteVMInstance", map[string]interface{}{
			"VMID": vmID,
		}, &deleteResp)
		Expect(err).NotTo(HaveOccurred(), "DeleteVMInstance request failed")
		Expect(deleteResp.RetCode).To(Equal(0), "DeleteVMInstance returned error: %s", deleteResp.Message)
		GinkgoWriter.Printf("[DELETE] DeleteVMInstance called for %s\n", vmID)

		By("Step 5: Verifying VM disappears from normal listing (moved to recycle bin, timeout 120s)")
		waitForVMDisappear(ctx, client, vmID, 120*time.Second)
		GinkgoWriter.Printf("[VERIFY] VM %s successfully deleted (moved to recycle bin)\n", vmID)

		By("Step 6: Confirming VM is in recycle bin")
		var recycleResp struct {
			framework.BaseResponse
			TotalCount int `json:"TotalCount"`
			Infos      []struct {
				ResourceID   string `json:"ResourceID"`
				ResourceType string `json:"ResourceType"`
				State        string `json:"State"`
			} `json:"Infos"`
		}
		err = client.Do(ctx, "DescribeRecycledResource", map[string]interface{}{
			"ResourceIDs": []string{vmID},
		}, &recycleResp)
		Expect(err).NotTo(HaveOccurred(), "DescribeRecycledResource failed")
		Expect(recycleResp.RetCode).To(Equal(0), "DescribeRecycledResource returned error: %s", recycleResp.Message)

		// The VM should be found in the recycle bin
		found := false
		for _, r := range recycleResp.Infos {
			if r.ResourceID == vmID {
				found = true
				GinkgoWriter.Printf("[VERIFY] VM %s found in recycle bin (State=%s)\n", vmID, r.State)
				break
			}
		}
		Expect(found).To(BeTrue(), "VM %s not found in recycle bin after deletion", vmID)

		By("Step 7: Permanently destroying VM from recycle bin")
		var terminateResp framework.GenericResponse
		err = client.Do(ctx, "TerminateResource", map[string]interface{}{
			"ResourceID": vmID,
		}, &terminateResp)
		Expect(err).NotTo(HaveOccurred(), "TerminateResource request failed")
		Expect(terminateResp.RetCode).To(Equal(0), "TerminateResource returned error: %s", terminateResp.Message)
		GinkgoWriter.Printf("[CLEANUP] VM %s permanently destroyed from recycle bin\n", vmID)
	})
})
