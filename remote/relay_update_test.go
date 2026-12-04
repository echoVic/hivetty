package remote

import (
	"net/http"
	"path/filepath"
	"testing"
)

func TestVersionOlder(t *testing.T) {
	for _, c := range []struct {
		deployed, current string
		older             bool
	}{
		{"0.4.4", "0.4.5", true}, {"0.4.5", "0.4.5", false}, {"0.4.6", "0.4.5", false},
		{"0.9.0", "0.10.0", true}, {"", "0.4.5", true}, {"dev", "0.4.5", true},
		{"0.4.4", "hivettyd", false}, {"", "dev", false},
		{"0.4.5-rc.1", "0.4.5", true}, {"0.4.6-rc.1", "0.4.5", false}, {"0.4.5+meta", "0.4.5", false},
	} {
		if got := versionOlder(c.deployed, c.current); got != c.older {
			t.Fatalf("versionOlder(%q, %q) = %v", c.deployed, c.current, got)
		}
	}
}

// startManagedRelay 起一个连着假中继、由一键部署托管的网关：中继上报 relayVersion，daemon 版本是 daemonVersion。
func startManagedRelay(t *testing.T, f *fakeCloudflare, relayVersion, daemonVersion string, withToken bool) (*Gateway, *memorySecrets) {
	t.Helper()
	relay := &fakeRelay{version: relayVersion}
	const relayURL = "https://relay.example.test"
	store := OpenStore(filepath.Join(t.TempDir(), "remote.json"))
	if err := store.Update(func(c *Config) error {
		c.Enabled, c.RelayURL, c.RelayKey = true, relayURL, "k"
		c.RelayManaged = &RelayManaged{AccountID: testAccount, Version: relayVersion}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	g := newGateway(store, newFakeBackend(), daemonVersion)
	sec := newMemorySecrets()
	if withToken {
		_ = sec.Set(testAccount, f.token)
	}
	g.secrets = sec
	g.tuneDeploy = func(d *relayDeployer) {
		f.tune(d)
		d.http = handlerClient(http.HandlerFunc(relay.handleVersion))
	}
	if g.beginRelayUpdate(relayURL, false) {
		g.runRelayUpdate(relayURL)
	}
	return g, sec
}

func TestRelayAutoUpdatesAfterUpgrade(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "k"}, workersDev: true})
	g, _ := startManagedRelay(t, f, "0.4.4", "0.4.5", true)
	waitUntil(t, "中继更新到 0.4.5", func() bool { return g.store.Snapshot().RelayManaged.Version == "0.4.5" })
	wk := f.worker(testAccount, relayScriptName)
	if wk.version != "0.4.5" || wk.secrets["ACCESS_KEY"] != "k" {
		t.Fatal("应更新代码并保留密钥")
	}
	if m := g.Status().RelayManaged; m.UpdateError != "" || m.Updating {
		t.Fatalf("更新后状态不对: %+v", m)
	}
}

func TestRelayAutoUpdateSkipsWhenNotOlder(t *testing.T) {
	put := "PUT /accounts/" + testAccount + "/workers/scripts/" + relayScriptName
	for _, c := range []struct{ relay, daemon string }{{"0.4.5", "0.4.5"}, {"0.4.6", "0.4.5"}, {"0.4.4", "hivettyd"}} {
		f := newFakeCloudflare(t)
		startManagedRelay(t, f, c.relay, c.daemon, true)
		if f.count(put) != 0 {
			t.Fatalf("中继 %s、daemon %s 时不应更新", c.relay, c.daemon)
		}
	}
}

func TestRelayAutoUpdateFailureAndRetry(t *testing.T) {
	f := newFakeCloudflare(t)
	f.putWorker(testAccount, relayScriptName, &fakeWorker{migrationTag: relayMigrationTag, version: "0.4.4", secrets: map[string]string{"ACCESS_KEY": "k"}, workersDev: true})
	g, sec := startManagedRelay(t, f, "", "0.4.5", false)
	waitUntil(t, "记下失败", func() bool { m := g.Status().RelayManaged; return m.UpdateError == errNoSecret.Error() && !m.Updating })

	_ = sec.Set(testAccount, f.token)
	if err := g.RetryRelayUpdate(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "重试成功", func() bool {
		m := g.Status().RelayManaged
		return m.Version == "0.4.5" && m.UpdateError == "" && !m.Updating
	})
}

func TestRetryRelayUpdateNeedsManagedRelay(t *testing.T) {
	g := newGateway(OpenStore(filepath.Join(t.TempDir(), "remote.json")), newFakeBackend(), "0.4.5")
	if err := g.RetryRelayUpdate(); err != errUpdateUnavailable {
		t.Fatalf("没有托管的中继时应拒绝: %v", err)
	}
}

func TestUpdateErrorText(t *testing.T) {
	for _, status := range []int{401, 403} {
		if got := updateErrorText(&cfError{Status: status, Code: 10000, Message: "Authentication error"}); got != errUpdateToken.Error() {
			t.Fatalf("HTTP %d: %q", status, got)
		}
	}
	if got := updateErrorText(&cfError{Status: 500, Code: 10013, Message: "boom"}); got != (&cfError{Status: 500, Code: 10013, Message: "boom"}).Error() {
		t.Fatalf("其它错误应原样给出: %q", got)
	}
}
