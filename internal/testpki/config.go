package testpki

import "strings"

// ExternalConfig exercises pre-issued files with the same sample fleet that
// the managed sandbox uses. Keep the original spelling of the other fields.
func ExternalConfig(config string) string {
	const files = `  caFile: /etc/gantry-controller-tls/ca.crt
  certFile: /etc/gantry-controller-tls/tls.crt
  keyFile: /etc/gantry-controller-tls/tls.key`
	return strings.NewReplacer("  mode: managed", "  mode: external", "  serverName: 127.0.0.1", files,
		"  identityFile: /var/lib/gantry/identity.json", files).Replace(config)
}
