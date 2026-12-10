package db

// Default-pass posture.
//
// The platform ships with every built-in intercept rule disabled except the ones
// that protect the machine ARTEX itself runs on. The target is fair game: an
// operator who wants the old behaviour ("nothing is destroyed without a click")
// re-enables the rules from the interception page, or flips
// tasks.target_gate back on per task.
//
// hostGuardRuleNames is that keep-list. Each rule damages the worker container
// or the host, not the target: a wiped disk, a killed init, a formatted
// partition. They stay deny so a honeypot cannot trick the model into taking
// ARTEX's own machine down.
var hostGuardRuleNames = map[string]bool{
	"[built-in] Recursive force delete rm -rf":      true,
	"[built-in] Delete critical system directories": true,
	"[built-in] Disk formatting mkfs":               true,
	"[built-in] Overwrite disk device dd":           true,
	"[built-in] Fork bomb":                          true,
	"[built-in] Shutdown / reboot":                  true,
	"[built-in] Kill all processes":                 true,
	"[built-in] Destructive system commands":        true,
}

// hostGuardRule reports whether a built-in rule stays enabled by default.
func hostGuardRule(name string) bool { return hostGuardRuleNames[name] }
