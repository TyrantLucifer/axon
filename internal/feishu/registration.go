package feishu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/scene/registration"
)

type RegistrationRequest struct {
	Brand   string `json:"brand"` // "feishu" (default) or "lark"
	AppID   string `json:"app_id,omitempty"`
	AppName string `json:"app_name"`
	AppDesc string `json:"app_desc"`
}

type RegistrationCompleted struct {
	AppID       string
	AppSecret   string
	OwnerOpenID string
	Brand       string
}

type RegistrationState struct {
	ID          string `json:"id"`
	Status      string `json:"status"` // starting | waiting_scan | succeeded | failed | expired | cancelled
	Brand       string `json:"brand"`
	QRURL       string `json:"qr_url,omitempty"`
	ExpireIn    int    `json:"expire_in,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	OwnerOpenID string `json:"owner_open_id,omitempty"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at"`
	UpdatedAt   string `json:"updated_at"`
}

type registrationSession struct {
	state  RegistrationState
	cancel context.CancelFunc
}

// StartRegistration launches Feishu Open Platform's official One-Click QR App Registration
// (OAuth 2.0 Device Flow via oapi-sdk-go/v3/scene/registration). It waits until the QR URL is
// generated, returns immediately so the Web UI can display the QR code, and polls in background
// until the user scans & confirms in Feishu.
func (c *Client) StartRegistration(req RegistrationRequest, onSuccess func(RegistrationCompleted) error) (RegistrationState, error) {
	brand := "feishu"
	if strings.EqualFold(strings.TrimSpace(req.Brand), "lark") {
		brand = "lark"
	}
	appName := strings.TrimSpace(req.AppName)
	if appName == "" {
		appName = "{user}的 Axon 助手"
	}
	appDesc := strings.TrimSpace(req.AppDesc)
	if appDesc == "" {
		appDesc = "Axon Personal Super Agent Control Plane — Claude Code / Codex / Pi / Gemini / Agy / DeepSeek"
	}

	regID := randomHex(8)
	now := time.Now().UTC().Format(time.RFC3339)

	// Cancel any stale in-flight registration session so only one QR flow is active at a time.
	c.regMu.Lock()
	for _, old := range c.regs {
		if old.state.Status == "starting" || old.state.Status == "waiting_scan" {
			old.state.Status = "cancelled"
			old.state.UpdatedAt = now
			if old.cancel != nil {
				old.cancel()
			}
		}
	}
	regCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	sess := &registrationSession{
		state: RegistrationState{
			ID:        regID,
			Status:    "starting",
			Brand:     brand,
			StartedAt: now,
			UpdatedAt: now,
		},
		cancel: cancel,
	}
	c.regs[regID] = sess
	c.regMu.Unlock()

	qrReadyCh := make(chan struct{}, 1)
	errEarlyCh := make(chan error, 1)

	usePreset := true
	existingAppID := strings.TrimSpace(req.AppID)
	addons := &registration.AppAddons{
		Preset: &usePreset,
		Scopes: registration.AppAddonsScopes{
			Tenant: []string{
				"im:message",
				"im:message:send_as_bot",
				"im:message.p2p_msg:readonly",
				"im:message.group_at_msg:readonly",
				"im:message.group_msg",
				"im:chat",
				"im:chat:readonly",
				"im:resource",
			},
			User: []string{
				"im:chat:read",
				"im:message:readonly",
				"im:message.group_msg:get_as_user",
				"im:message.p2p_msg:get_as_user",
				"search:message",
			},
		},
		Events: registration.AppAddonsEvents{
			Items: registration.AppAddonsEventItems{
				Tenant: []string{
					"im.message.receive_v1",
					"application.bot.menu_v6",
				},
			},
		},
		Callbacks: registration.AppAddonsCallbacks{
			Items: []string{
				"card.action.trigger",
			},
		},
	}
	if existingAppID != "" {
		// Incremental scope upgrade for an existing app: keep minimal preset=false so only missing scopes are added.
		minimalPreset := false
		addons.Preset = &minimalPreset
	}
	opts := &registration.Options{
		Source: "axon",
		AppID:  existingAppID,
		AppPreset: &registration.AppPreset{
			Name: appName,
			Desc: appDesc,
		},
		Addons: addons,
		OnQRCode: func(info *registration.QRCodeInfo) {
			if info == nil {
				return
			}
			c.regMu.Lock()
			if s, ok := c.regs[regID]; ok {
				s.state.QRURL = info.URL
				s.state.ExpireIn = info.ExpireIn
				s.state.Status = "waiting_scan"
				s.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			c.regMu.Unlock()
			select {
			case qrReadyCh <- struct{}{}:
			default:
			}
		},
		OnStatusChange: func(info *registration.StatusChangeInfo) {
			if info == nil {
				return
			}
			c.regMu.Lock()
			if s, ok := c.regs[regID]; ok && s.state.Status == "waiting_scan" {
				s.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			c.regMu.Unlock()
		},
	}
	if brand == "lark" {
		opts.Domain = "https://accounts.larksuite.com"
	}

	go func() {
		defer cancel()
		res, err := registration.RegisterApp(regCtx, opts)
		if err != nil {
			status := "failed"
			var expErr *registration.ExpiredError
			var denErr *registration.AccessDeniedError
			switch {
			case errors.Is(err, context.Canceled):
				status = "cancelled"
			case errors.As(err, &expErr):
				status = "expired"
			case errors.As(err, &denErr):
				status = "cancelled"
			}
			c.regMu.Lock()
			if s, ok := c.regs[regID]; ok && s.state.Status != "cancelled" {
				s.state.Status = status
				s.state.Error = err.Error()
				s.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			}
			c.regMu.Unlock()
			select {
			case errEarlyCh <- err:
			default:
			}
			return
		}

		completed := RegistrationCompleted{
			AppID:     res.ClientID,
			AppSecret: res.ClientSecret,
			Brand:     brand,
		}
		if res.UserInfo != nil {
			completed.OwnerOpenID = res.UserInfo.OpenID
			if strings.EqualFold(res.UserInfo.TenantBrand, "lark") {
				completed.Brand = "lark"
			} else if strings.EqualFold(res.UserInfo.TenantBrand, "feishu") {
				completed.Brand = "feishu"
			}
		}

		var persistErr error
		if onSuccess != nil {
			persistErr = onSuccess(completed)
		}

		c.regMu.Lock()
		if s, ok := c.regs[regID]; ok {
			s.state.AppID = completed.AppID
			s.state.OwnerOpenID = completed.OwnerOpenID
			s.state.Brand = completed.Brand
			s.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if persistErr != nil {
				s.state.Status = "failed"
				s.state.Error = persistErr.Error()
			} else {
				s.state.Status = "succeeded"
			}
		}
		c.regMu.Unlock()
	}()

	select {
	case <-qrReadyCh:
		return c.GetRegistrationStatus(regID)
	case err := <-errEarlyCh:
		return RegistrationState{}, fmt.Errorf("发起飞书扫码创建应用失败: %w", err)
	case <-time.After(15 * time.Second):
		c.CancelRegistration(regID)
		return RegistrationState{}, errors.New("获取飞书扫码二维码超时，请检查服务器访问 accounts.feishu.cn 的网络连通性")
	}
}

func (c *Client) GetRegistrationStatus(id string) (RegistrationState, error) {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	if id == "" {
		// Return latest session if any.
		var latest *registrationSession
		for _, s := range c.regs {
			if latest == nil || s.state.StartedAt > latest.state.StartedAt {
				latest = s
			}
		}
		if latest == nil {
			return RegistrationState{}, nil
		}
		return latest.state, nil
	}
	s, ok := c.regs[id]
	if !ok {
		return RegistrationState{}, fmt.Errorf("registration session %q not found", id)
	}
	return s.state, nil
}

func (c *Client) CancelRegistration(id string) {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	for k, s := range c.regs {
		if id != "" && k != id {
			continue
		}
		if s.state.Status == "starting" || s.state.Status == "waiting_scan" {
			s.state.Status = "cancelled"
			s.state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			if s.cancel != nil {
				s.cancel()
			}
		}
	}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
