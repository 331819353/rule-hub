package platform

import "slices"

type serviceOutput string

const (
	// outputRules 只用于解析历史 JSONB 数据。
	outputRules       serviceOutput = "rules"
	outputConclusions serviceOutput = "conclusions"
	outputData        serviceOutput = "data"
	// outputCharts 与 outputData 是结论服务开放的独立接口，授权随结论服务的发行版。
	outputCharts serviceOutput = "charts"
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
