// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"flag"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	awsprovider "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/provider/aws"
)

func Run(ctx context.Context) error {
	endpoint := flag.String("endpoint", awsprovider.DefaultEndpoint, "Cloudemu AWS endpoint")
	cluster := flag.String("cluster", lab.DefaultCluster, "Kind cluster name")
	region := flag.String("region", awsprovider.DefaultRegion, "AWS region")
	clusterEndpoint := flag.String("cluster-endpoint", lab.DefaultClusterEndpoint, "Kind API endpoint")
	serviceCIDR := flag.String("service-cidr", "10.96.0.0/12", "Kind service CIDR")
	fixturePath := flag.String("config", "/etc/kaptain-dev/aws.yaml", "AWS fixture configuration")
	flag.Parse()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	config, err := awsprovider.NewConfig(*endpoint, *region)
	if err != nil {
		return err
	}
	ca, err := os.ReadFile(lab.ServiceAccountCA)
	if err != nil {
		return err
	}
	fixtureData, err := os.ReadFile(*fixturePath)
	if err != nil {
		return err
	}
	var fixture awsprovider.FixtureConfig
	if err := yaml.UnmarshalStrict(fixtureData, &fixture); err != nil {
		return err
	}
	data, err := awsprovider.Seed(ctx, config, *cluster, *clusterEndpoint, *serviceCIDR, ca, fixture)
	if err != nil {
		return err
	}
	files, err := data.Files()
	if err != nil {
		return err
	}
	kube, err := lab.NewKubernetesClient("")
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      lab.FixturesConfigMap,
			Namespace: lab.Namespace,
			Labels:    map[string]string{lab.OwnerLabel: *cluster},
		},
		Data: files,
	}
	configs := kube.ConfigMaps(lab.Namespace)
	existing, err := configs.Get(ctx, cm.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = configs.Create(ctx, cm, metav1.CreateOptions{})
	} else if err == nil {
		cm.ResourceVersion = existing.ResourceVersion
		_, err = configs.Update(ctx, cm, metav1.UpdateOptions{})
	}
	if err == nil {
		klog.InfoS("AWS fixtures initialized", "subnet", data.SubnetID, "ami", data.AMIID, "configMap", cm.Name)
	}
	return err
}
