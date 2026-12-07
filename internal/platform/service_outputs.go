package platform

import "slices"

type serviceOutput string

const (
	// Legacy constants kept only for backwards-compatible JSONB decoding.
	outputRules       serviceOutput = "rules"
	outputConclusions serviceOutput = "conclusions"
	outputData        serviceOutput = "data"
)

func availableOutputs(serviceType string) []serviceOutput {
	if serviceType == "conclusionService" {
		return []serviceOutput{outputConclusions}
	}
	return nil
}

func subscriptionOutputs(c *caller, key, serviceType string) []serviceOutput {
	if outputs, explicit := c.Outputs[key]; explicit {
		return outputs
	}
	return availableOutputs(serviceType)
}

func requireOutputs(c *caller, key, serviceType string, required ...serviceOutput) error {
	outputs := subscriptionOutputs(c, key, serviceType)
	if slices.ContainsFunc(required, func(output serviceOutput) bool { return !slices.Contains(outputs, output) }) {
		return issue(403, "OUTPUT_NOT_SUBSCRIBED", "调用方尚未订阅此输出", "")
	}
	return nil
}
