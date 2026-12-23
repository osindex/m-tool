//go:build !windows && !darwin

package sysproxy

import (
	"encoding/json"
	"errors"
)

type unsupported struct{}

func platformBackend() Backend { return unsupported{} }
func (unsupported) Snapshot() (json.RawMessage, error) {
	return nil, errors.New("此平台暂不支持自动系统代理")
}
func (unsupported) Enable(string, []string) error {
	return errors.New("此平台暂不支持自动系统代理")
}
func (unsupported) EnablePAC(string) error {
	return errors.New("此平台暂不支持自动系统代理")
}
func (unsupported) Restore(json.RawMessage) error {
	return errors.New("此平台暂不支持自动系统代理")
}
func (unsupported) Clear() error {
	return errors.New("此平台暂不支持自动系统代理")
}
