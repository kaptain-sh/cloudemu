// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package aws

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/shlex"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

type Kubelet struct {
	MaxPods            *int64            `json:"maxPods"`
	PodsPerCore        int64             `json:"podsPerCore"`
	KubeReserved       map[string]string `json:"kubeReserved"`
	SystemReserved     map[string]string `json:"systemReserved"`
	EvictionHard       map[string]string `json:"evictionHard"`
	RegisterWithTaints []corev1.Taint    `json:"registerWithTaints"`
	Labels             map[string]string `json:"-"`
	Hostname           string            `json:"-"`
	CLIMaps            map[string]bool   `json:"-"`
}

func (cfg *Config) Settings() (*Kubelet, error) {
	k := &Kubelet{Labels: map[string]string{}, CLIMaps: map[string]bool{}}
	if len(cfg.Kubelet.Config) > 0 {
		if err := json.Unmarshal(cfg.Kubelet.Config, k); err != nil {
			return nil, err
		}
	}
	tokens := []string{}
	for _, flag := range cfg.Kubelet.Flags {
		words, err := shlex.Split(flag)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, words...)
	}
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if !strings.HasPrefix(token, "--") {
			return nil, fmt.Errorf("invalid kubelet flag %q", token)
		}
		name, value, found := strings.Cut(strings.TrimPrefix(token, "--"), "=")
		if !found {
			i++
			if i == len(tokens) || strings.HasPrefix(tokens[i], "--") {
				return nil, fmt.Errorf("missing value for --%s", name)
			}
			value = tokens[i]
		}
		if err := k.applyFlag(name, value); err != nil {
			return nil, err
		}
	}
	for key, value := range k.Labels {
		if len(validation.IsQualifiedName(key)) != 0 || len(validation.IsValidLabelValue(value)) != 0 {
			return nil, fmt.Errorf("invalid node label %s=%s", key, value)
		}
	}
	seen := map[string]bool{}
	for _, t := range k.RegisterWithTaints {
		identity := t.Key + ":" + string(t.Effect)
		if len(validation.IsQualifiedName(t.Key)) != 0 || len(validation.IsValidLabelValue(t.Value)) != 0 || seen[identity] {
			return nil, fmt.Errorf("invalid or duplicate taint %s", identity)
		}
		switch t.Effect {
		case corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute, corev1.TaintEffectPreferNoSchedule:
		default:
			return nil, fmt.Errorf("invalid taint effect %s", t.Effect)
		}
		seen[identity] = true
	}
	if (k.MaxPods != nil && *k.MaxPods <= 0) || k.PodsPerCore < 0 {
		return nil, fmt.Errorf("invalid pod limits")
	}
	return k, nil
}

func (k *Kubelet) applyFlag(name, value string) error {
	switch name {
	case "node-labels":
		labels, err := pairs(value, "=")
		if err != nil {
			return err
		}
		for key, value := range labels {
			k.Labels[key] = value
		}
	case "hostname-override":
		if len(validation.IsDNS1123Subdomain(value)) != 0 {
			return fmt.Errorf("invalid hostname override")
		}
		k.Hostname = value
	case "register-with-taints":
		k.RegisterWithTaints = nil
		if value != "" {
			for _, entry := range strings.Split(value, ",") {
				text, effect, ok := strings.Cut(entry, ":")
				if !ok {
					return fmt.Errorf("invalid taint %q", entry)
				}
				key, value, _ := strings.Cut(text, "=")
				k.RegisterWithTaints = append(k.RegisterWithTaints, corev1.Taint{Key: key, Value: value, Effect: corev1.TaintEffect(effect)})
			}
		}
	case "max-pods", "pods-per-core":
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid --%s", name)
		}
		if name == "max-pods" {
			k.MaxPods = &n
		} else {
			k.PodsPerCore = n
		}
	case "kube-reserved", "system-reserved", "eviction-hard":
		target := &k.KubeReserved
		delimiter := "="
		if name == "system-reserved" {
			target = &k.SystemReserved
		}
		if name == "eviction-hard" {
			target = &k.EvictionHard
			delimiter = "<"
		}
		if !k.CLIMaps[name] {
			*target = map[string]string{}
			k.CLIMaps[name] = true
		}
		values, err := pairs(value, delimiter)
		if err != nil {
			return err
		}
		for key, value := range values {
			(*target)[key] = value
		}
	default:
		return fmt.Errorf("kubelet flag --%s is not simulated", name)
	}
	return nil
}

func pairs(value, delimiter string) (map[string]string, error) {
	out := map[string]string{}
	if value == "" {
		return out, nil
	}
	for _, entry := range strings.Split(value, ",") {
		key, value, ok := strings.Cut(entry, delimiter)
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid map entry %q", entry)
		}
		out[key] = value
	}
	return out, nil
}
