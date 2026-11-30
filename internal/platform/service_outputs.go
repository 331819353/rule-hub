package platform

import "slices"

type serviceOutput string

const (
	outputRules       serviceOutput = "rules"
	outputConclusions serviceOutput = "conclusions"
	outputData        serviceOutput = "data"
)

func availableOutputs(serviceType string) []serviceOutput {
	switch serviceType {
	case "ruleService":
		return []serviceOutput{outputRules}
	case "conclusionService":
		return []serviceOutput{outputConclusions}
	case "dataService":
		return []serviceOutput{outputData}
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
