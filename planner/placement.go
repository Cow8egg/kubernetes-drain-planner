package planner

import (
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/kubernetes/pkg/scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/noderesources"
)

// Use the same filter implementations during search and independent replay.
func resources(cpu, memory, slots int) v1.ResourceList {
	return v1.ResourceList{
		v1.ResourceCPU:    *resource.NewMilliQuantity(int64(cpu), resource.DecimalSI),
		v1.ResourceMemory: *resource.NewQuantity(int64(memory)<<20, resource.BinarySI),
		v1.ResourcePods:   *resource.NewQuantity(int64(slots), resource.DecimalSI),
	}
}

func asPod(p Pod) *v1.Pod {
	pod := &v1.Pod{}
	pod.Name = p.Name
	if p.Zone != "" {
		pod.Spec.NodeSelector = map[string]string{v1.LabelTopologyZone: p.Zone}
	}
	req := resources(p.CPU, p.Memory, 0)
	delete(req, v1.ResourcePods)
	pod.Spec.Containers = []v1.Container{{Name: "work", Resources: v1.ResourceRequirements{Requests: req}}}
	return pod
}

func fits(n Node, residents []Pod, p Pod) bool {
	node := &v1.Node{}
	node.Name = n.Name
	node.Labels = map[string]string{v1.LabelTopologyZone: n.Zone}
	node.Status.Allocatable = resources(n.CPU, n.Memory, n.Slots)
	candidate := asPod(p)
	match, err := nodeaffinity.GetRequiredNodeAffinity(candidate).Match(node)
	if err != nil || !match {
		return false
	}
	info := framework.NewNodeInfo()
	info.SetNode(node)
	for _, q := range residents {
		info.AddPod(asPod(q))
	}
	return len(noderesources.Fits(candidate, info, nil, noderesources.ResourceRequestsOptions{})) == 0
}
