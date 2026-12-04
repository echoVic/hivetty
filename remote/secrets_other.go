//go:build !darwin

package remote

// 只有 macOS 上有钥匙串，其它系统不提供一键部署中继。
const relayDeploySupported = false

func defaultSecretStore() secretStore { return noSecrets{} }

type noSecrets struct{}

func (noSecrets) Get(string) (string, error) { return "", errNoSecret }
func (noSecrets) Set(string, string) error   { return errDeployUnsupported }
func (noSecrets) Delete(string) error        { return nil }
