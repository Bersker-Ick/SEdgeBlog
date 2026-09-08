package updater

const ConfigurationSchemaVersion = 1

// ConfigurationSchemaFingerprint names the supported managed configuration
// structure. It intentionally excludes instance IDs, tokens and mutable values.
func ConfigurationSchemaFingerprint() string {
	return digest([]byte(`{"executors":1,"format":1,"resources":1,"targets":1}`))
}
