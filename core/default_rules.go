package main

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
)

//go:embed default_rules.json
var defaultRuleCatalog []byte

func loadBuiltInRules(platform string, localRules []Rule) ([]Rule, error) {
	if !supportsFullDashboard(platform) {
		return nil, nil
	}
	rules, err := parseRuleCatalog(defaultRuleCatalog)
	if err != nil {
		return nil, fmt.Errorf("内置分流规则无法加载：%w", err)
	}
	if len(localRules) == 0 {
		return rules, nil
	}

	type ruleMatch struct{ kind, value string }
	localMatches := make(map[ruleMatch]struct{}, len(localRules))
	for _, rule := range localRules {
		localMatches[ruleMatch{rule.Type, strings.ToLower(rule.Value)}] = struct{}{}
	}
	return slices.DeleteFunc(rules, func(rule Rule) bool {
		_, overridden := localMatches[ruleMatch{rule.Type, strings.ToLower(rule.Value)}]
		return overridden
	}), nil
}
