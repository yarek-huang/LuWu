package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// AdminFileName is the file in the data directory that lets the local CLI
// reach the loopback administration channel of the running service. It holds
// the listen address and the shared secret of this process, mode 0600, and is
// removed when the service stops: while it exists and answers, the service is
// running and will issue a bootstrap credential, revoke every session, or
// reset the administrator password without a restart.
const AdminFileName = ".luwu.admin"

// AdminFile is the content of .luwu.admin.
type AdminFile struct {
	Listen string `json:"listen"`
	Secret string `json:"secret"`
	PID    int    `json:"pid"`
}

// WriteAdminFile writes .luwu.admin atomically with mode 0600.
func WriteAdminFile(dataDir, listen, secret string, pid int) error {
	body, err := json.Marshal(AdminFile{Listen: listen, Secret: secret, PID: pid})
	if err != nil {
		return fmt.Errorf("control: encode admin file: %w", err)
	}
	path := filepath.Join(dataDir, AdminFileName)
	tmp, err := os.CreateTemp(dataDir, ".luwu-admin-*")
	if err != nil {
		return fmt.Errorf("control: create admin file: %w", err)
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("control: set admin file permissions: %w", err)
	}
	if _, err := tmp.Write(body); err != nil {
		cleanup()
		return fmt.Errorf("control: write admin file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("control: sync admin file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("control: close admin file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("control: install admin file: %w", err)
	}
	return nil
}

// ReadAdminFile reads .luwu.admin of a data directory.
func ReadAdminFile(dataDir string) (AdminFile, error) {
	var admin AdminFile
	body, err := os.ReadFile(filepath.Join(dataDir, AdminFileName))
	if err != nil {
		return admin, fmt.Errorf("control: read admin file: %w", err)
	}
	if err := json.Unmarshal(body, &admin); err != nil {
		return admin, fmt.Errorf("control: decode admin file: %w", err)
	}
	if admin.Listen == "" || admin.Secret == "" {
		return admin, errors.New("control: admin file is incomplete")
	}
	return admin, nil
}

// RemoveAdminFile removes .luwu.admin. A missing file is not an error.
func RemoveAdminFile(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, AdminFileName))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("control: remove admin file: %w", err)
	}
	return nil
}

// localAdminEnvelope is the response shape of every local-admin endpoint.
type localAdminEnvelope struct {
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// LocalAdminCall sends one request over the loopback administration channel and
// decodes the `data` object of the answer into out. Only a process that can
// read the 0600 admin file knows the secret it presents.
func LocalAdminCall(ctx context.Context, admin AdminFile, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("control: encode admin request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+admin.Listen+path, reader)
	if err != nil {
		return fmt.Errorf("control: build admin request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(httpapi.LocalAdminHeader, admin.Secret)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("控制服务未响应（%s）：%w", admin.Listen, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("control: read admin response: %w", err)
	}
	var env localAdminEnvelope
	_ = json.Unmarshal(raw, &env)
	if resp.StatusCode != http.StatusOK {
		if env.Error != nil && env.Error.Code != "" {
			return fmt.Errorf("控制服务拒绝请求（%d %s）：%s", resp.StatusCode, env.Error.Code, env.Error.Message)
		}
		return fmt.Errorf("控制服务返回 %d", resp.StatusCode)
	}
	if out == nil || len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("control: decode admin response: %w", err)
	}
	return nil
}
