package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/setup"
)

func TestSetupCreatesAdminAndSession(t *testing.T) {
	for _, tc := range []struct {
		mode                setup.Mode
		workspace, expected string
	}{
		{setup.ModeSolo, "", "Alex Owner's Workspace"},
		{setup.ModeTeam, " My workspace ", "My workspace"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			a := testServer(t)
			if err := a.bootstrapAdmin("", ""); err != nil {
				t.Fatal(err)
			}
			local := setupSocketClient(t, a)
			h := a.api()
			token := readSetupToken(t, local, "GET", "token", 200)
			accountRequest(t, h, "POST", "setup", `{"username":"owner","password":"setup-password"}`, nil, 401)
			accountRequest(t, h, "POST", "setup", `{"token":"wrong","username":"owner","password":"setup-password"}`, nil, 401)
			accountRequest(t, h, "POST", "setup", `{"token":"`+token+`","username":"owner","password":"setup-password","email":"not-an-email"}`, nil, 400)
			accountRequest(t, h, "GET", "system/network-detect", "", nil, 401)
			body, err := json.Marshal(setupInput{Token: token, Username: " owner ", DisplayName: " Alex Owner ", Email: " alex@example.com ", Password: "setup-password", WorkspaceName: tc.workspace, Mode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			resp := accountRequest(t, h, "POST", "setup", string(body), nil, 201)
			var result map[string]string
			if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || result["id"] == "" || result["workspace_id"] == "" || result["workspace_name"] != tc.expected {
				t.Fatal(resp.Body.String(), err)
			}
			cookies := resp.Result().Cookies()
			if len(cookies) != 2 || cookies[0].Name != accessCookie || cookies[1].Name != refreshCookie || !cookies[0].HttpOnly || !cookies[1].HttpOnly {
				t.Fatal("setup did not issue the standard login cookies")
			}
			me := accountRequest(t, h, "GET", "me", "", cookies[0], 200)
			for _, want := range []string{`"username":"owner"`, `"display_name":"Alex Owner"`, `"email":"alex@example.com"`, `"platform_admin":true`, `"setup_completed":true`} {
				if !strings.Contains(me.Body.String(), want) {
					t.Fatal(me.Body.String())
				}
			}
			workspace := accountRequest(t, h, "GET", "workspaces/"+result["workspace_id"], "", cookies[0], 200)
			var ws Record
			if err := json.Unmarshal(workspace.Body.Bytes(), &ws); err != nil || ws.Name != tc.expected {
				t.Fatal(workspace.Body.String(), err)
			}
			if stored, err := a.store.Get(result["workspace_id"]); err != nil || stored.Owner != result["id"] {
				t.Fatal("personal workspace owner not persisted", err)
			}
			p, preset := a.platformPolicies(), setup.RecommendPolicies(tc.mode)
			if p.GitSource != (GitSourcePolicy{AllowLocal: preset.AllowLocalGit, AllowPrivateNetwork: preset.AllowPrivateGit}) ||
				p.Domains != (DomainPlatformPolicy{RequireDNSVerification: preset.RequireDNSVerification, RestrictProjectDomains: preset.RestrictProjectDomains, AdminBypass: preset.AdminBypass}) {
				t.Fatalf("unexpected platform policies: %+v", p)
			}
			accountRequest(t, h, "GET", "system/network-detect?mode="+string(tc.mode), "", cookies[0], 200)
			user, err := a.createUser("member", "member-password")
			if err != nil || user == "" {
				t.Fatal(err)
			}
			member := accountLogin(t, h, "member", "member-password")
			accountRequest(t, h, "GET", "system/network-detect", "", member, 403)
			if a.setupToken != "" {
				t.Fatal("setup code remains in memory")
			}
			readSetupToken(t, local, "GET", "token", 409)
			readSetupToken(t, local, "POST", "token/regenerate", 409)
			accountRequest(t, h, "POST", "setup/verify", `{"token":"`+token+`"}`, nil, 409)
		})
	}
}

func TestSetupUnixSocketCanCreateAdminWithoutCode(t *testing.T) {
	a := testServer(t)
	if err := a.bootstrapAdmin("", ""); err != nil {
		t.Fatal(err)
	}
	c := setupSocketClient(t, a)
	resp, err := c.Post("http://startship/api/setup", "application/json", strings.NewReader(`{"username":"owner","password":"setup-password","enforce_totp":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || !a.platformPolicies().Security.RequireTOTP {
		t.Fatal(resp.StatusCode)
	}
}

func TestSetupURLsRespectListeners(t *testing.T) {
	n := setup.Network{Interfaces: []setup.Interface{
		{Kind: setup.KindTailscale, Addresses: []string{"100.64.0.10"}},
		{Kind: setup.KindLAN, Addresses: []string{"192.168.0.2", "fe80::1%eth0"}},
		{Kind: setup.KindPublic, Addresses: []string{"2001:db8::10"}},
	}}
	port, urls := setupURLs([]string{":9001"}, n)
	want := []string{"http://localhost:9001", "http://100.64.0.10:9001", "http://192.168.0.2:9001", "http://[2001:db8::10]:9001"}
	if port != "9001" || !reflect.DeepEqual(urls, want) {
		t.Fatal(port, urls)
	}
	port, urls = setupURLs([]string{"127.0.0.1:9002"}, n)
	if port != "9002" || !reflect.DeepEqual(urls, []string{"http://localhost:9002", "http://127.0.0.1:9002"}) {
		t.Fatal(port, urls)
	}
	port, urls = setupURLs(nil, n)
	if port != "" || len(urls) != 0 {
		t.Fatal(port, urls)
	}
}
