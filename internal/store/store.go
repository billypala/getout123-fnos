// Package store 负责配置、状态、token 的落盘。
// 全部走原子写；token 加密落盘，权限 0600。
package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/billypala/getout123-fnos/platform"
)

const stateVersion = 1

// Store 是配置 + token 的唯一入口。并发安全。
type Store struct {
	dir string

	mu    sync.Mutex
	cfg   Settings
	token string
}

// DefaultDestPath 默认下载目录（用户目录下的 123取回）。
func DefaultDestPath() string { return platform.DefaultDestPath() }

// Open 打开（必要时创建）数据目录并载入配置与 token。
func Open(dir string) (*Store, error) {
	if dir == "" {
		d, err := platform.DefaultDataDir()
		if err != nil {
			return nil, err
		}
		dir = d
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	s := &Store{dir: dir, cfg: defaultSettings()}
	if err := s.loadConfig(); err != nil {
		return nil, err
	}
	// 首次运行时把默认下载目录建出来，免得状态页显示 0 字节可用空间。
	if s.cfg.DestPath == DefaultDestPath() {
		if _, err := os.Stat(s.cfg.DestPath); os.IsNotExist(err) {
			_ = os.MkdirAll(s.cfg.DestPath, 0o755)
		}
	}
	s.token = s.readTokenFromDisk()
	return s, nil
}

func defaultSettings() Settings {
	return Settings{
		DestPath:          DefaultDestPath(),
		Concurrency:       2,
		PreserveStructure: true,
		AutoStart:         true,
		VerifyMd5:         false,
	}
}

func (s *Store) configPath() string { return filepath.Join(s.dir, "config.json") }

// statePath 状态文件路径。
func (s *Store) statePath() string { return filepath.Join(s.dir, "state.json") }

// Dir 数据目录。
func (s *Store) Dir() string { return s.dir }

func (s *Store) loadConfig() error {
	b, err := os.ReadFile(s.configPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 首次运行，用默认值，真正落盘等第一次改设置
		}
		return fmt.Errorf("读取配置失败：%w", err)
	}
	var cfg Settings
	if err := json.Unmarshal(b, &cfg); err != nil {
		// 配置文件损坏不该让程序起不来：备份后用默认值。
		_ = os.Rename(s.configPath(), s.configPath()+".broken")
		return nil
	}
	cfg.Normalize()
	s.cfg = cfg
	return nil
}

// Settings 返回当前设置的副本。
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// PatchSettings 在锁内改设置并立即落盘。fn 拿到的值已 Normalize。
func (s *Store) PatchSettings(fn func(*Settings)) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.cfg
	fn(&cfg)
	cfg.Normalize()
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return s.cfg, err
	}
	if err := atomicWrite(s.configPath(), b, 0o600); err != nil {
		return s.cfg, fmt.Errorf("保存配置失败：%w", err)
	}
	s.cfg = cfg
	return cfg, nil
}

// saveConfigLocked 在**已持锁**的情况下把配置落盘。
// 给 SetToken / ClearToken / SetTokenState 用（它们已经在锁内，不能再去调 PatchSettings）。
func (s *Store) saveConfigLocked() error {
	cfg := s.cfg
	cfg.Normalize()
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWrite(s.configPath(), b, 0o600); err != nil {
		return fmt.Errorf("保存配置失败：%w", err)
	}
	s.cfg = cfg
	return nil
}

// Token 返回内存里的明文 token（只在进程内使用，永不出接口）。
func (s *Store) Token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// SetToken 加密落盘并更新内存。
func (s *Store) SetToken(tok string) error {
	blob, err := encrypt(tok)
	if err != nil {
		return fmt.Errorf("加密 token 失败：%w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := atomicWrite(s.tokenPath(), blob, 0o600); err != nil {
		return fmt.Errorf("保存 token 失败：%w", err)
	}
	if err := os.Chmod(s.tokenPath(), 0o600); err != nil {
		return fmt.Errorf("设置 token 文件权限失败：%w", err)
	}
	s.token = tok
	// 刚拿到的新 token 视为有效；探活或真实调用发现过期会再改。
	s.cfg.TokenState = TokenStateValid
	return s.saveConfigLocked()
}

// ClearToken 退出登录：删文件 + 清内存。
func (s *Store) ClearToken() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = ""
	s.cfg.TokenState = TokenStateNone
	if err := s.saveConfigLocked(); err != nil {
		return err
	}
	if err := os.Remove(s.tokenPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// TokenState 返回 token 的已知有效性。有 token 但状态未知（老版本升级上来）时
// 保守地报 expired——启动后的探活会在一两秒内纠正成 valid。
func (s *Store) TokenState() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == "" {
		return TokenStateNone
	}
	switch s.cfg.TokenState {
	case TokenStateValid, TokenStateExpired:
		return s.cfg.TokenState
	default:
		return TokenStateExpired
	}
}

// SetTokenState 更新并持久化 token 有效性。
func (s *Store) SetTokenState(state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == "" {
		state = TokenStateNone
	}
	if s.cfg.TokenState == state {
		return nil
	}
	s.cfg.TokenState = state
	return s.saveConfigLocked()
}

// LoadState 读取任务表。文件不存在返回空。
func (s *Store) LoadState() (State, error) {
	st := State{Version: stateVersion}
	b, err := os.ReadFile(s.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return st, fmt.Errorf("读取任务状态失败：%w", err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		_ = os.Rename(s.statePath(), s.statePath()+".broken")
		return State{Version: stateVersion}, nil
	}
	return st, nil
}

// SaveState 原子写任务表。
func (s *Store) SaveState(st State) error {
	st.Version = stateVersion
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return atomicWrite(s.statePath(), b, 0o600)
}
