//go:build integration

// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package tests

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"sigs.k8s.io/yaml"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	awsprovider "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/provider/aws"
)

// TestAWSLifecycle uses an explicitly configured local endpoint and kubeconfig.
// Pods are scheduled by the real Kind scheduler; KWOK simulates their status.
func TestAWSLifecycle(t *testing.T) {
	endpoint, kubeconfig := os.Getenv("KAPTAIN_DEV_ENDPOINT"), os.Getenv("KUBECONFIG")
	if endpoint == "" || kubeconfig == "" {
		t.Skip("set KAPTAIN_DEV_ENDPOINT and KUBECONFIG for the Kind lab")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	kube, err := lab.NewKubernetesClient(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	cm, err := kube.ConfigMaps(lab.Namespace).Get(ctx, lab.FixturesConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var f awsprovider.FixtureResources
	if err := json.Unmarshal([]byte(cm.Data["aws.json"]), &f); err != nil {
		t.Fatal(err)
	}
	config, err := awsprovider.NewConfig(endpoint, f.Region)
	if err != nil {
		t.Fatal(err)
	}
	cloud := ec2.NewFromConfig(config)
	// Exercise the native tag wildcard semantics used by AWSNodeTemplate.
	subnets, err := cloud.DescribeSubnets(ctx,
		&ec2.DescribeSubnetsInput{Filters: []types.Filter{{Name: aws.String("tag:kaptain.sh/discovery"),
			Values: []string{f.ClusterName[:1] + "*"}}}})
	if err != nil || len(subnets.Subnets) == 0 {
		t.Fatalf("tag wildcard lookup: subnets=%v error=%v", subnets, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(cm.Data["nodeconfig.yaml"]), &doc); err != nil {
		t.Fatal(err)
	}
	runID := strings.ToLower(time.Now().UTC().Format("150405.000000"))
	doc["spec"].(map[string]any)["kubelet"] = map[string]any{"flags": []string{"--node-labels=kaptain.sh/test-run=" + runID,
		"--register-with-taints=workload=batch:NoSchedule"}}
	data, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	out, err := cloud.RunInstances(ctx,
		&ec2.RunInstancesInput{ImageId: aws.String(f.AMIID),
			InstanceType:       types.InstanceTypeM5Large,
			MinCount:           aws.Int32(1),
			MaxCount:           aws.Int32(1),
			SubnetId:           aws.String(f.SubnetID),
			SecurityGroupIds:   []string{f.SecurityGroupID},
			IamInstanceProfile: &types.IamInstanceProfileSpecification{Name: aws.String(f.InstanceProfile)},
			UserData:           aws.String(base64.StdEncoding.EncodeToString(data)),
			BlockDeviceMappings: []types.BlockDeviceMapping{{DeviceName: aws.String("/dev/xvda"),
				Ebs: &types.EbsBlockDevice{VolumeSize: aws.Int32(40),
					VolumeType: types.VolumeTypeGp3, DeleteOnTermination: aws.Bool(true)}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Instances) != 1 {
		t.Fatalf("expected one instance, got %d", len(out.Instances))
	}
	id := out.Instances[0].InstanceId
	terminated := false
	t.Cleanup(func() {
		if terminated {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := cloud.TerminateInstances(cleanup, &ec2.TerminateInstancesInput{InstanceIds: []string{aws.ToString(id)}})
		if err != nil {
			t.Log("cleanup instance:", err)
		}
	})
	nodeName := waitForNode(t, ctx, kube, runID, aws.ToString(id))
	checkPodScheduling(t, ctx, kube, f.ClusterName, runID, nodeName)
	if _, err := cloud.TerminateInstances(ctx, &ec2.TerminateInstancesInput{InstanceIds: []string{aws.ToString(id)}}); err != nil {
		t.Fatal(err)
	}
	terminated = true
	err = wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		nodes, err := kube.Nodes().List(ctx, metav1.ListOptions{LabelSelector: "kaptain.sh/test-run=" + runID})
		return err == nil && len(nodes.Items) == 0, err
	})
	if err != nil {
		t.Fatal("wait for Node deletion:", err)
	}
}

func waitForNode(t *testing.T, ctx context.Context, kube coreclient.CoreV1Interface, runID, id string) string {
	t.Helper()
	var nodeName string
	err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		nodes, err := kube.Nodes().List(ctx, metav1.ListOptions{LabelSelector: "kaptain.sh/test-run=" + runID})
		if err != nil {
			return false, err
		}
		for _, node := range nodes.Items {
			for _, condition := range node.Status.Conditions {
				if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue && !node.Spec.Unschedulable {
					if !strings.HasSuffix(node.Spec.ProviderID,
						"/"+id) || node.Status.Capacity.StorageEphemeral().Value() != 40*1024*1024*1024 {
						t.Errorf("incorrect provider ID or disk capacity: %+v", node)
					}
					nodeName = node.Name
					return true, nil
				}
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatal("wait for simulated Node Ready:", err)
	}
	return nodeName
}

func checkPodScheduling(t *testing.T, ctx context.Context, kube coreclient.CoreV1Interface, cluster, runID, nodeName string) {
	t.Helper()
	pod, err := kube.Pods(lab.Namespace).Create(ctx,
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{GenerateName: "kaptain-dev-smoke-",
			Labels: map[string]string{lab.OwnerLabel: cluster}},
			Spec: corev1.PodSpec{NodeSelector: map[string]string{"kaptain.sh/test-run": runID},
				Tolerations: []corev1.Toleration{{Key: "workload",
					Value:    "batch",
					Effect:   corev1.TaintEffectNoSchedule,
					Operator: corev1.TolerationOpEqual}},
				Containers: []corev1.Container{{Name: "pause",
					Image: "registry.k8s.io/pause:3.10"}}}},
		metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = kube.Pods(lab.Namespace).Delete(cleanup, pod.Name, metav1.DeleteOptions{GracePeriodSeconds: aws.Int64(0)})
	})
	err = wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		p, err := kube.Pods(lab.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return p.Spec.NodeName == nodeName && p.Status.Phase == corev1.PodRunning, nil
	})
	if err != nil {
		t.Fatal("wait for real scheduler and KWOK Pod status:", err)
	}
}
