package core

import (
	"net/url"
	"testing"
)

func TestOIDCPendingFlowRejectedAfterProviderDisableOrReplacement(t *testing.T) {
	for _, mode := range []string{"disable", "replace"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			before := newCoreOIDCFixture(t)
			defer before.server.Close()
			after := newCoreOIDCFixture(t)
			defer after.server.Close()
			settings := AuthSettings{LocalEnabled: true, OIDC: OIDCSettings{Enabled: true, Issuer: before.server.URL, ClientID: "flyway-test", ClientSecret: "oidc-client-secret", RedirectURL: "https://manager.example/api/v1/auth/oidc/callback", CAFile: before.caFile}}
			_, err := f.s.UpdateSettings(testCtx, f.trace(), settings)
			must(t, err)
			oldUser, err := f.s.CreateUser(testCtx, f.trace(), UserInput{Username: "oidc-before", Provider: "oidc", Issuer: before.server.URL, Subject: "oidc-subject-alice", Role: "Viewer"})
			must(t, err)
			newUser, err := f.s.CreateUser(testCtx, f.trace(), UserInput{Username: "oidc-after", Provider: "oidc", Issuer: after.server.URL, Subject: "oidc-subject-alice", Role: "Operator"})
			must(t, err)
			start := func(idp *coreOIDCFixture) (string, string) {
				location, cookie, e := f.s.OIDCStart(testCtx)
				must(t, e)
				u, e := url.Parse(location)
				must(t, e)
				idp.challenge, idp.nonce = u.Query().Get("code_challenge"), u.Query().Get("nonce")
				return u.Query().Get("state"), cookie
			}
			state, cookie := start(before)
			// Both authorities can issue a valid token for the same browser challenge;
			// a callback must still belong to the configuration that began its flow.
			after.challenge, after.nonce = before.challenge, before.nonce
			changed := settings
			if mode == "disable" {
				changed.OIDC.Enabled = false
			} else {
				changed.OIDC.Issuer, changed.OIDC.CAFile = after.server.URL, after.caFile
			}
			_, err = f.s.UpdateSettings(testCtx, f.trace(), changed)
			must(t, err)
			result, raw, err := f.s.OIDCCallback(testCtx, Trace{}, state, cookie, "good")
			status(t, err, 401)
			if raw != "" || result.User.ID != "" {
				t.Fatal("changed provider configuration issued a session from a stale flow")
			}
			if mode == "disable" {
				_, _, err = f.s.OIDCStart(testCtx)
				status(t, err, 503)
			}
			_, err = f.s.UpdateSettings(testCtx, f.trace(), settings)
			must(t, err)
			_, _, err = f.s.OIDCCallback(testCtx, Trace{}, state, cookie, "good")
			status(t, err, 401) // Restoring settings cannot resurrect a consumed flow.
			var sessions int
			must(t, f.db.SQL.QueryRow("SELECT count(*) FROM sessions WHERE user_id IN (?,?)", oldUser.ID, newUser.ID).Scan(&sessions))
			if sessions != 0 {
				t.Fatal("rejected or replayed callback retained an external session")
			}
			expected, idp := oldUser, before
			if mode == "replace" {
				_, err = f.s.UpdateSettings(testCtx, f.trace(), changed)
				must(t, err)
				expected, idp = newUser, after
			}
			state, cookie = start(idp)
			result, _, err = f.s.OIDCCallback(testCtx, Trace{}, state, cookie, "good")
			must(t, err)
			if result.User.ID != expected.ID || result.User.Role != expected.Role {
				t.Fatal("a fresh flow did not map to the current authority's registered identity")
			}
			admin, err := f.s.AuthenticateSession(testCtx, f.session)
			must(t, err)
			if !admin.Admin() {
				t.Fatal("OIDC settings changes invalidated local Admin access")
			}
		})
	}
}

func TestOIDCProviderChangedDuringTokenExchange(t *testing.T) {
	f := newFixture(t)
	idp := newCoreOIDCFixture(t)
	defer idp.server.Close()
	settings := AuthSettings{LocalEnabled: true, OIDC: OIDCSettings{Enabled: true, Issuer: idp.server.URL, ClientID: "flyway-test", ClientSecret: "oidc-client-secret", RedirectURL: "https://manager.example/api/v1/auth/oidc/callback", CAFile: idp.caFile}}
	_, err := f.s.UpdateSettings(testCtx, f.trace(), settings)
	must(t, err)
	user, err := f.s.CreateUser(testCtx, f.trace(), UserInput{Username: "retired", Provider: "oidc", Issuer: idp.server.URL, Subject: "oidc-subject-alice", Role: "Admin"})
	must(t, err)
	location, cookie, err := f.s.OIDCStart(testCtx)
	must(t, err)
	auth, err := url.Parse(location)
	must(t, err)
	idp.challenge, idp.nonce = auth.Query().Get("code_challenge"), auth.Query().Get("nonce")
	changed := make(chan error, 1)
	idp.onExchange = func() {
		settings.OIDC.Enabled = false
		_, e := f.s.UpdateSettings(testCtx, f.trace(), settings)
		changed <- e
	}
	_, raw, err := f.s.OIDCCallback(testCtx, Trace{}, auth.Query().Get("state"), cookie, "good")
	select {
	case e := <-changed:
		must(t, e)
	default:
		t.Fatal("token exchange was not reached")
	}
	status(t, err, 401)
	var sessions int
	must(t, f.db.SQL.QueryRow("SELECT count(*) FROM sessions WHERE user_id=?", user.ID).Scan(&sessions))
	if raw != "" || sessions != 0 {
		t.Fatal("stale authority issued a session")
	}
}
