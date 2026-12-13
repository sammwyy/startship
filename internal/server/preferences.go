package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"
)

const maxSidebarItems = 64

var sidebarItemKey = regexp.MustCompile(`^(workspace|project):[a-z0-9-]{1,40}$`)

type sidebarPreferences struct {
	Favorites []string `json:"favorites"`
	Hidden    []string `json:"hidden"`
}

type userPreferences struct {
	Sidebar sidebarPreferences `json:"sidebar"`
}

func (a *Server) userPreferences(uid string) (userPreferences, error) {
	var raw string
	err := a.store.DB.QueryRow("SELECT sidebar FROM user_preferences WHERE user_id=?", uid).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return userPreferences{}, err
	}
	var p userPreferences
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &p.Sidebar)
	}
	p.Sidebar, _ = normalizeSidebar(p.Sidebar)
	return p, nil
}

// normalizeSidebar keeps the first copy of each valid key, and a favorite is never also hidden.
func normalizeSidebar(s sidebarPreferences) (sidebarPreferences, bool) {
	valid := true
	seen := map[string]bool{}
	clean := func(keys []string) []string {
		out := []string{}
		for _, key := range keys {
			if !sidebarItemKey.MatchString(key) {
				valid = false
				continue
			}
			if !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
		return out
	}
	s.Favorites = clean(s.Favorites)
	s.Hidden = clean(s.Hidden)
	if len(s.Favorites) > maxSidebarItems || len(s.Hidden) > maxSidebarItems {
		valid = false
	}
	return s, valid
}

func (a *Server) preferencesAPI(w http.ResponseWriter, r *http.Request, uid string) {
	switch r.Method {
	case "GET":
		p, err := a.userPreferences(uid)
		if err != nil {
			fail(w, 500, "preferences unavailable")
			return
		}
		reply(w, 200, p)
	case "PUT":
		var v userPreferences
		if decode(w, r, &v) != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		sidebar, ok := normalizeSidebar(v.Sidebar)
		if !ok {
			fail(w, 400, "sidebar items must be up to 64 workspace or project section keys")
			return
		}
		raw, _ := json.Marshal(sidebar)
		if _, err := a.store.DB.Exec(`INSERT INTO user_preferences(user_id,sidebar,updated_at) VALUES(?,?,?)
			ON CONFLICT(user_id) DO UPDATE SET sidebar=excluded.sidebar, updated_at=excluded.updated_at`, uid, string(raw), time.Now().Unix()); err != nil {
			fail(w, 500, "preferences update failed")
			return
		}
		a.live.publish(liveEvent{changeKey: "account_preferences:" + uid})
		reply(w, 200, userPreferences{Sidebar: sidebar})
	default:
		w.Header().Set("Allow", "GET, PUT")
		fail(w, 405, "method not allowed")
	}
}
