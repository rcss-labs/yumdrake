package spec

// KnownFields lists every key the parser accepts for a file kind
// ("Accounts", "Service", "Job" or "Steps") as dotted paths, one entry per key
// including keys that only hold other keys. It returns nil for an unknown kind.
//
// Path notation:
//   - "." joins a key to its parent: "versions.pattern".
//   - "[]" follows a key whose value is a list; the keys of its items come
//     next: "environments[].name", "steps[].needs[].scope".
//   - "*" stands for a free-form map key (a service's environment name, a
//     job's group id) and is itself a path: "environments.*" is the block of
//     one environment, "environments.*.ecs_service" a key inside it.
//
// A "needs" item may also be a bare step name; only its mapping form has keys.
// The result is built from the same field tables the parser enforces.
func KnownFields(kind string) []string {
	var paths []string
	under := func(prefix string, keys []string) {
		for _, key := range keys {
			paths = append(paths, prefix+key)
		}
	}

	under("", headerFields)
	switch kind {
	case "Accounts":
		under("", accountsFile)
		under("accounts[].", accountFields)
		under("accounts[].environments[].", environmentFields)
		paths = append(paths, "accounts[].run_locations.*")
		under("accounts[].run_locations.*.", runLocationFields)
	case "Service":
		under("", serviceFile)
		under("versions.", versionsFields)
		paths = append(paths, "environments.*")
		under("environments.*.", serviceEnvFields)
		paths = append(paths, "environments.*.vars.*")
		for _, block := range []string{"ec2", "asg", "rds", "events"} {
			fields := tagSelectorFields
			if block == "events" {
				fields = eventsSelectorFields
			}
			under("environments.*."+block+".", fields)
			paths = append(paths, "environments.*."+block+".tags.*")
		}
		under("environments.*.lambda.", lambdaFields)
		under("environments.*.health.", healthFields)
		under("environments.*.logs.", logsFields)
		under("environments.*.env_files[].", envFileFields)
		under("environments.*.tomls[].", tomlFields)
	case "Job":
		under("", jobFile)
		under("environment.", jobEnvironment)
		paths = append(paths, "inputs.*")
		under("inputs.*.", inputFields)
		under("triggers[].", triggerFields)
		paths = append(paths, "triggers[].inputs.*")
		paths = append(paths, "groups.*")
		under("groups.*.", groupFields)
		under("approval.", approvalFields)
		under("approval.when.", approvalWhen)
		under("approval.from.", approverFields)
		under("approval.from[].", approvalFromEntry)
		under("requires[].", requiresFields)
		under("requires[].when.", requiresWhen)
		under("notify.", notifyFields)
		under("notify.webhook.", webhookFields)
		under("notify.coralogix.", coralogixFields)
		under("notify.grafana.", grafanaFields)
		under("notify.datadog.", datadogFields)
		under("steps[].", stepFields)
		under("steps[].", includeKeys)
		paths = append(paths, "steps[].with.*")
		paths = append(paths, "steps[].env.*", "steps[].secrets.*", "steps[].inputs.*", "steps[].versions.*", "steps[].headers.*")
		under("steps[].retry.", retryFields)
		under("steps[].batch.", batchFields)
		under("steps[].scan.", scanFields)
		under("steps[].signed_by.", signedByFields)
		under("steps[].scan.approve.", approverFields)
		under("steps[].approve.", approverFields)
		under("steps[].from.", approverFields)
		under("steps[].cache_control[].", cacheControlFields)
		under("steps[].needs[].", needFields)
		under("steps[].alias_target.", aliasTargetFields)
		under("steps[].to.", lambdaToFields)
		under("steps[].check.", lambdaShiftCheckKeys)
		paths = append(paths, "steps[].weights.*")
		paths = append(paths, terraDuckTelFieldPaths("steps[].")...)
		paths = append(paths, "steps[].set.*")
		under("on_failure.", onFailureFields)
		under("on_success.", stepBlockFields)
		under("always.", stepBlockFields)
		for _, block := range []string{"on_failure", "on_success", "always"} {
			under(block+".steps[].", stepFields)
			paths = append(paths, block+".steps[].env.*", block+".steps[].secrets.*", block+".steps[].inputs.*", block+".steps[].versions.*", block+".steps[].headers.*")
			under(block+".steps[].retry.", retryFields)
			under(block+".steps[].batch.", batchFields)
			under(block+".steps[].scan.", scanFields)
			under(block+".steps[].signed_by.", signedByFields)
			under(block+".steps[].scan.approve.", approverFields)
			under(block+".steps[].approve.", approverFields)
			under(block+".steps[].from.", approverFields)
			under(block+".steps[].cache_control[].", cacheControlFields)
			under(block+".steps[].needs[].", needFields)
			under(block+".steps[].alias_target.", aliasTargetFields)
			under(block+".steps[].to.", lambdaToFields)
			under(block+".steps[].check.", lambdaShiftCheckKeys)
			paths = append(paths, block+".steps[].weights.*")
			paths = append(paths, terraDuckTelFieldPaths(block+".steps[].")...)
			paths = append(paths, block+".steps[].set.*")
		}
	case "Steps":
		under("", stepsFileKeys)
		under("steps[].", stepFields)
		paths = append(paths, "steps[].env.*", "steps[].secrets.*", "steps[].inputs.*", "steps[].versions.*", "steps[].headers.*")
		under("steps[].retry.", retryFields)
		under("steps[].batch.", batchFields)
		under("steps[].scan.", scanFields)
		under("steps[].signed_by.", signedByFields)
		under("steps[].scan.approve.", approverFields)
		under("steps[].approve.", approverFields)
		under("steps[].from.", approverFields)
		under("steps[].cache_control[].", cacheControlFields)
		under("steps[].needs[].", needFields)
		under("steps[].alias_target.", aliasTargetFields)
		under("steps[].to.", lambdaToFields)
		under("steps[].check.", lambdaShiftCheckKeys)
		paths = append(paths, "steps[].weights.*")
		paths = append(paths, terraDuckTelFieldPaths("steps[].")...)
		paths = append(paths, "steps[].set.*")
	default:
		return nil
	}
	return paths
}
