//go:build darwin

package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// relayDeploySupported：macOS 上有钥匙串，可以一键部署并自动更新中继。
const relayDeploySupported = true

// keychainService 是钥匙串里通用密码条目的服务名，账户名是 Cloudflare 账号 ID。
const keychainService = "Hivetty Relay Deploy"

func defaultSecretStore() secretStore {
	return keychainSecrets{service: keychainService, run: runSecurity}
}

// keychainSecrets 用系统的 security 工具读写钥匙串。
type keychainSecrets struct {
	service string
	run     func(script string) (string, error)
}

// runSecurity 把命令从标准输入交给 security -i，Token 不会出现在任何进程的命令行参数里。
func runSecurity(script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(script)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	msg := errb.String()
	if strings.Contains(msg, "-25300") || strings.Contains(msg, "The specified item could not be found in the keychain") {
		return "", errNoSecret
	}
	if err != nil || strings.Contains(msg, "security:") {
		// security 可能在错误中复述命令，因此不返回原始输出。
		return "", errors.New("钥匙串操作失败")
	}
	return out.String(), nil
}

func (k keychainSecrets) Get(account string) (string, error) {
	if !cfAccountPattern.MatchString(account) {
		return "", errNoSecret
	}
	out, err := k.run(fmt.Sprintf("find-generic-password -s %q -a %q -w\n", k.service, account))
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(out)
	if !cfTokenPattern.MatchString(tok) {
		return "", errNoSecret
	}
	return tok, nil
}

func (k keychainSecrets) Set(account, secret string) error {
	if !cfAccountPattern.MatchString(account) || !cfTokenPattern.MatchString(secret) {
		return errors.New("Token 或账号 ID 格式不对，没有存进钥匙串")
	}
	_, err := k.run(fmt.Sprintf("add-generic-password -U -s %q -a %q -w %q\n", k.service, account, secret))
	return err
}

func (k keychainSecrets) Delete(account string) error {
	if !cfAccountPattern.MatchString(account) {
		return nil
	}
	_, err := k.run(fmt.Sprintf("delete-generic-password -s %q -a %q\n", k.service, account))
	if errors.Is(err, errNoSecret) {
		return nil
	}
	return err
}
