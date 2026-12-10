package db

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Settings keys of the built-in proxy module. The topology is one JSON
// document; the subscription URL is its own key so it is sealed like the other
// credential-bearing settings.
const (
	ProxyModuleSetting       = "proxy_module"
	ProxySubscriptionSetting = "proxy_subscription"
)

// ProxyModuleState is the stored topology. It carries no secret: the
// subscription URL is read and written through its own key.
type ProxyModuleState struct {
	Mode       string   `json:"mode"`
	MihomoPort int      `json:"mihomo_port,omitempty"`
	TorPort    int      `json:"tor_port,omitempty"`
	Chain      []string `json:"chain,omitempty"`
	Selector   string   `json:"selector,omitempty"`
	// ManualProxy is the address the "manual" mode publishes: the operator's
	// own proxy, kept here instead of the old settings field.
	ManualProxy string `json:"manual_proxy,omitempty"`
	// Failover lets mihomo switch to another node when the picked one dies.
	Failover bool `json:"failover,omitempty"`
}

// GetProxyModule reads the stored topology. An absent document is the zero
// value (mode "", which the panel reads as "off"), not an error.
func (d *DB) GetProxyModule() (ProxyModuleState, error) {
	var st ProxyModuleState
	raw, ok, err := d.GetSetting(ProxyModuleSetting)
	if err != nil {
		return st, fmt.Errorf("read %s: %w", ProxyModuleSetting, err)
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return st, nil
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return ProxyModuleState{}, fmt.Errorf("parse %s: %w", ProxyModuleSetting, err)
	}
	return st, nil
}

// SetProxyModule stores the topology.
func (d *DB) SetProxyModule(st ProxyModuleState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return d.SetSetting(ProxyModuleSetting, string(raw))
}

// GetProxySubscription returns the stored subscription URL ("" when unset).
func (d *DB) GetProxySubscription() (string, error) {
	v, ok, err := d.GetSetting(ProxySubscriptionSetting)
	if err != nil || !ok {
		return "", err
	}
	return strings.TrimSpace(v), nil
}

// SetProxySubscription stores the subscription URL. An empty value clears it.
func (d *DB) SetProxySubscription(url string) error {
	return d.SetSetting(ProxySubscriptionSetting, strings.TrimSpace(url))
}
