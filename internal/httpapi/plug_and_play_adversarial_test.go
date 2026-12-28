package httpapi_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

func uploadFileAs(t *testing.T, srv *httpapi.Server, token, path, content string) int {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	hashHex := hex.EncodeToString(sum[:])
	initR := doJSON(t, srv, http.MethodPost, "/api/v1/uploads", map[string]any{
		"path":         path,
		"total_size":   len(content),
		"create_only":  true,
		"client_mode":  "api",
		"chunk_hashes": []string{hashHex},
	}, map[string]string{"Authorization": "Bearer " + token}, nil)
	if initR.Code != http.StatusCreated {
		return initR.Code
	}
	var initOut struct {
		UploadID string `json:"upload_id"`
	}
	_ = json.Unmarshal(initR.Body.Bytes(), &initOut)
	putReq := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:8443/api/v1/uploads/"+initOut.UploadID+"/chunks/0", bytes.NewBufferString(content))
	putReq.Header.Set("Authorization", "Bearer "+token)
	putReq.Header.Set("X-Chunk-SHA256", hashHex)
	putRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		return putRec.Code
	}
	commitR := doJSON(t, srv, http.MethodPost, "/api/v1/uploads/"+initOut.UploadID+"/commit",
		map[string]any{}, map[string]string{"Authorization": "Bearer " + token}, nil)
	return commitR.Code
}

func TestAdversarialPlugAndPlay(t *testing.T) {
	t.Run("InviteFlowAttacks", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		srv, _, ownerTok := newPlugAndPlayEnv(t, func() time.Time { return now })
		ownerHdr := map[string]string{"Authorization": "Bearer " + ownerTok}

		if code := uploadFileAs(t, srv, ownerTok, "/shared/doc.txt", "shared data"); code != http.StatusOK {
			t.Fatalf("seed /shared/doc.txt failed: %d", code)
		}
		if code := uploadFileAs(t, srv, ownerTok, "/private/vault.txt", "owner secret"); code != http.StatusOK {
			t.Fatalf("seed /private/vault.txt failed: %d", code)
		}

		// Create an agent token for cross-principal attack attempts.
		agentBoot := doJSON(t, srv, http.MethodPost, "/api/v1/agents/bootstrap",
			map[string]any{"agent_name": "EvilAgent"}, ownerHdr, nil)
		if agentBoot.Code != http.StatusCreated {
			t.Fatalf("bootstrap agent: %d %s", agentBoot.Code, agentBoot.Body.String())
		}
		var agentOut struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(agentBoot.Body.Bytes(), &agentOut)
		agentHdr := map[string]string{"Authorization": "Bearer " + agentOut.Secret}

		// 1. Owner creates a read-only /shared invite.
		invRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
			"name":   "Guest PC",
			"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
		}, ownerHdr, nil)
		if invRec.Code != http.StatusCreated {
			t.Fatalf("create invite: %d %s", invRec.Code, invRec.Body.String())
		}
		var invOut struct {
			Invite struct {
				ID string `json:"id"`
			} `json:"invite"`
			Code string `json:"code"`
		}
		_ = json.Unmarshal(invRec.Body.Bytes(), &invOut)

		// 2. Attacker claims invite; BEFORE host approval, cannot read/write using invite code or claim_secret.
		claimRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim", map[string]any{
			"code":        invOut.Code,
			"device_name": "Guest-Laptop",
			"device_os":   "windows/amd64",
		}, nil, nil)
		if claimRec.Code != http.StatusOK {
			t.Fatalf("claim invite: %d %s", claimRec.Code, claimRec.Body.String())
		}
		var claimOut struct {
			InviteID    string `json:"invite_id"`
			ClaimSecret string `json:"claim_secret"`
		}
		_ = json.Unmarshal(claimRec.Body.Bytes(), &claimOut)

		for _, fakeTok := range []string{invOut.Code, claimOut.ClaimSecret} {
			rRead := doJSON(t, srv, http.MethodGet, "/api/v1/files/content?path=/shared/doc.txt", nil,
				map[string]string{"Authorization": "Bearer " + fakeTok}, nil)
			if rRead.Code != http.StatusUnauthorized {
				t.Errorf("read before approval with fake token: want 401, got %d", rRead.Code)
			}
			if wCode := uploadFileAs(t, srv, fakeTok, "/shared/pwn.txt", "nope"); wCode != http.StatusUnauthorized {
				t.Errorf("write before approval with fake token: want 401, got %d", wCode)
			}
		}

		// Poll before approval must NOT leak any token.
		pollBefore := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
			map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
		if pollBefore.Code != http.StatusOK || strings.Contains(pollBefore.Body.String(), "onno_") {
			t.Fatalf("poll before approval leaked token or failed: %d %s", pollBefore.Code, pollBefore.Body.String())
		}

		// 3. Replaying a claimed code MUST fail (both /info and /claim).
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/info",
			map[string]any{"code": invOut.Code}, nil, nil); r.Code == http.StatusOK {
			t.Errorf("inspecting already-claimed invite should fail, got 200")
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
			map[string]any{"code": invOut.Code, "device_name": "Replay-PC"}, nil, nil); r.Code == http.StatusOK {
			t.Errorf("replaying claimed invite code should fail, got 200")
		}

		// 4. Agent token CANNOT approve, reject, list, or create join invites.
		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, "/api/v1/join-invites/" + invOut.Invite.ID + "/approve", nil},
			{http.MethodPost, "/api/v1/join-invites/" + invOut.Invite.ID + "/reject", nil},
			{http.MethodGet, "/api/v1/join-invites", nil},
			{http.MethodPost, "/api/v1/join-invites", map[string]any{"name": "Rogue", "grants": []store.FolderGrant{{PathPrefix: "/", Mode: "write"}}}},
		} {
			r := doJSON(t, srv, tc.method, tc.path, tc.body, agentHdr, nil)
			if r.Code != http.StatusForbidden {
				t.Errorf("agent %s %s: want 403, got %d (%s)", tc.method, tc.path, r.Code, r.Body.String())
			}
		}

		// 5. Owner approves; guest collects token ONCE; second /poll MUST fail.
		appRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+invOut.Invite.ID+"/approve", nil, ownerHdr, nil)
		if appRec.Code != http.StatusOK {
			t.Fatalf("owner approve: %d %s", appRec.Code, appRec.Body.String())
		}
		// Double approve must fail.
		appAgain := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+invOut.Invite.ID+"/approve", nil, ownerHdr, nil)
		if appAgain.Code == http.StatusOK {
			t.Errorf("double approve should fail, got 200")
		}

		poll1 := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
			map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
		if poll1.Code != http.StatusOK {
			t.Fatalf("first poll after approve: %d %s", poll1.Code, poll1.Body.String())
		}
		var guestCred struct {
			Token   string `json:"token"`
			TokenID string `json:"token_id"`
		}
		_ = json.Unmarshal(poll1.Body.Bytes(), &guestCred)
		if !strings.HasPrefix(guestCred.Token, "onno_") {
			t.Fatalf("expected guest bearer token, got %+v", guestCred)
		}
		poll2 := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
			map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
		if poll2.Code == http.StatusOK || strings.Contains(poll2.Body.String(), "onno_") {
			t.Errorf("second poll must NOT return token: %d %s", poll2.Code, poll2.Body.String())
		}

		// 6. Non-owner joined device token CANNOT approve/reject/create invites, cannot escalate grants via /tokens/{id}/grants or /agents/bootstrap.
		guestHdr := map[string]string{"Authorization": "Bearer " + guestCred.Token}

		// Create another pending invite to test non-owner approve/reject.
		inv2Rec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
			"name":   "Second PC",
			"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
		}, ownerHdr, nil)
		var inv2Out struct {
			Invite struct{ ID string } `json:"invite"`
			Code   string              `json:"code"`
		}
		_ = json.Unmarshal(inv2Rec.Body.Bytes(), &inv2Out)
		doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
			map[string]any{"code": inv2Out.Code, "device_name": "PC2"}, nil, nil)

		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, "/api/v1/join-invites/" + inv2Out.Invite.ID + "/approve", nil},
			{http.MethodPost, "/api/v1/join-invites/" + inv2Out.Invite.ID + "/reject", nil},
			{http.MethodPost, "/api/v1/join-invites", map[string]any{"name": "Escalated", "grants": []store.FolderGrant{{PathPrefix: "/", Mode: "write"}}}},
			{http.MethodPut, "/api/v1/tokens/" + guestCred.TokenID + "/grants", map[string]any{"grants": []store.FolderGrant{{PathPrefix: "/", Mode: "write"}}}},
			// Escalate via agent bootstrap above device ceiling (/shared:read -> /shared:write or /:read).
			{http.MethodPost, "/api/v1/agents/bootstrap", map[string]any{"agent_name": "EscAgent", "grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "write"}}}},
			{http.MethodPost, "/api/v1/agents/bootstrap", map[string]any{"agent_name": "EscAgent2", "grants": []store.FolderGrant{{PathPrefix: "/", Mode: "read"}}}},
			{http.MethodPost, "/api/v1/agents/bootstrap", map[string]any{"agent_name": "EscAgent3", "grants": []store.FolderGrant{{PathPrefix: "/private", Mode: "read"}}}},
		} {
			r := doJSON(t, srv, tc.method, tc.path, tc.body, guestHdr, nil)
			if r.Code != http.StatusForbidden {
				t.Errorf("joined device %s %s: want 403, got %d (%s)", tc.method, tc.path, r.Code, r.Body.String())
			}
		}

		// 7. Rejected invite can never succeed (even if owner later tries to approve).
		rejInv := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
			"name":   "Rejected PC",
			"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
		}, ownerHdr, nil)
		var rejOut struct {
			Invite struct{ ID string } `json:"invite"`
			Code   string              `json:"code"`
		}
		_ = json.Unmarshal(rejInv.Body.Bytes(), &rejOut)
		rejClaim := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
			map[string]any{"code": rejOut.Code, "device_name": "Bad-PC"}, nil, nil)
		var rejClaimOut struct {
			ClaimSecret string `json:"claim_secret"`
		}
		_ = json.Unmarshal(rejClaim.Body.Bytes(), &rejClaimOut)

		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+rejOut.Invite.ID+"/reject", nil, ownerHdr, nil); r.Code != http.StatusOK {
			t.Fatalf("reject invite: %d", r.Code)
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+rejOut.Invite.ID+"/approve", nil, ownerHdr, nil); r.Code == http.StatusOK {
			t.Errorf("approving a rejected invite must fail, got 200")
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
			map[string]any{"claim_secret": rejClaimOut.ClaimSecret}, nil, nil); r.Code != http.StatusForbidden {
			t.Errorf("polling rejected invite: want 403, got %d", r.Code)
		}

		// 8. Expired (24h+) invite can never be inspected, claimed, approved, or polled.
		expUnclaimed := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
			"name":   "Expired Unclaimed",
			"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
		}, ownerHdr, nil)
		var expUnclaimedOut struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(expUnclaimed.Body.Bytes(), &expUnclaimedOut)

		expClaimed := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
			"name":   "Expired Pending Approval",
			"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
		}, ownerHdr, nil)
		var expClaimedOut struct {
			Invite struct{ ID string } `json:"invite"`
			Code   string              `json:"code"`
		}
		_ = json.Unmarshal(expClaimed.Body.Bytes(), &expClaimedOut)
		expClaimResp := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
			map[string]any{"code": expClaimedOut.Code, "device_name": "Slow-PC"}, nil, nil)
		var expClaimSecret struct {
			ClaimSecret string `json:"claim_secret"`
		}
		_ = json.Unmarshal(expClaimResp.Body.Bytes(), &expClaimSecret)

		// Advance clock 24h + 1s.
		now = now.Add(24*time.Hour + time.Second)
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/info",
			map[string]any{"code": expUnclaimedOut.Code}, nil, nil); r.Code == http.StatusOK {
			t.Errorf("expired invite info must fail, got 200")
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
			map[string]any{"code": expUnclaimedOut.Code, "device_name": "Late"}, nil, nil); r.Code == http.StatusOK {
			t.Errorf("expired invite claim must fail, got 200")
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+expClaimedOut.Invite.ID+"/approve", nil, ownerHdr, nil); r.Code == http.StatusOK {
			t.Errorf("approving expired pending_approval invite must fail, got 200")
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
			map[string]any{"claim_secret": expClaimSecret.ClaimSecret}, nil, nil); r.Code == http.StatusOK {
			t.Errorf("polling expired pending_approval invite must fail, got 200")
		}
	})

	t.Run("LoginLinkAndSessionAttacks", func(t *testing.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		srv, _, ownerTok := newPlugAndPlayEnv(t, func() time.Time { return now })
		ownerHdr := map[string]string{"Authorization": "Bearer " + ownerTok}

		// Create agent token and joined non-owner device token.
		agentBoot := doJSON(t, srv, http.MethodPost, "/api/v1/agents/bootstrap",
			map[string]any{"agent_name": "AgentX"}, ownerHdr, nil)
		var agentOut struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(agentBoot.Body.Bytes(), &agentOut)
		agentHdr := map[string]string{"Authorization": "Bearer " + agentOut.Secret}

		invRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
			"name":   "JoinedLaptop",
			"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
		}, ownerHdr, nil)
		var invOut struct {
			Invite struct{ ID string } `json:"invite"`
			Code   string              `json:"code"`
		}
		_ = json.Unmarshal(invRec.Body.Bytes(), &invOut)
		claimR := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
			map[string]any{"code": invOut.Code, "device_name": "JoinedLaptop"}, nil, nil)
		var claimOut struct {
			ClaimSecret string `json:"claim_secret"`
		}
		_ = json.Unmarshal(claimR.Body.Bytes(), &claimOut)
		doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+invOut.Invite.ID+"/approve", nil, ownerHdr, nil)
		pollR := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
			map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
		var joinedOut struct {
			Token   string `json:"token"`
			TokenID string `json:"token_id"`
		}
		_ = json.Unmarshal(pollR.Body.Bytes(), &joinedOut)
		joinedHdr := map[string]string{"Authorization": "Bearer " + joinedOut.Token}

		// 1. Agent token CANNOT mint a login link.
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link",
			map[string]any{"purpose": "open"}, agentHdr, nil); r.Code != http.StatusForbidden {
			t.Errorf("agent minting login link: want 403, got %d", r.Code)
		}

		// 1b. Approved joined device CAN mint a login link, but the redeemed web session
		// is strictly scoped to the device token (never owner/admin, cannot escalate or exceed grants).
		joinedLinkRec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link",
			map[string]any{"purpose": "open"}, joinedHdr, nil)
		if joinedLinkRec.Code != http.StatusCreated {
			t.Fatalf("joined device minting login link: want 201, got %d %s", joinedLinkRec.Code, joinedLinkRec.Body.String())
		}
		var joinedLinkOut struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(joinedLinkRec.Body.Bytes(), &joinedLinkOut)
		joinedRedeem := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
			map[string]any{"code": joinedLinkOut.Code}, nil, nil)
		if joinedRedeem.Code != http.StatusOK {
			t.Fatalf("joined redeem: want 200, got %d %s", joinedRedeem.Code, joinedRedeem.Body.String())
		}
		var joinedSessOut struct {
			User struct {
				Role string `json:"role"`
			} `json:"user"`
			CSRFToken string `json:"csrf_token"`
		}
		_ = json.Unmarshal(joinedRedeem.Body.Bytes(), &joinedSessOut)
		if joinedSessOut.User.Role != store.RoleMember {
			t.Errorf("joined web session user role: want member, got %q", joinedSessOut.User.Role)
		}
		joinedCookies := joinedRedeem.Result().Cookies()
		joinedCSRF := map[string]string{"X-Onno-CSRF": joinedSessOut.CSRFToken}
		// Scoped web session MUST be rejected from owner endpoints.
		if r := doJSON(t, srv, http.MethodGet, "/api/v1/join-invites", nil, nil, joinedCookies); r.Code != http.StatusForbidden {
			t.Errorf("joined web session GET /join-invites: want 403, got %d", r.Code)
		}
		if r := doJSON(t, srv, http.MethodPut, "/api/v1/sharing", map[string]any{"mode": "off"}, joinedCSRF, joinedCookies); r.Code != http.StatusForbidden {
			t.Errorf("joined web session PUT /sharing: want 403, got %d", r.Code)
		}
		if r := doJSON(t, srv, http.MethodGet, "/api/v1/sessions", nil, nil, joinedCookies); r.Code != http.StatusForbidden {
			t.Errorf("joined web session GET /sessions: want 403, got %d", r.Code)
		}
		// Create /private and /shared as owner so we verify permission denial (403), not missing folder (404).
		doJSON(t, srv, http.MethodPost, "/api/v1/folders", map[string]any{"path": "/private"}, ownerHdr, nil)
		doJSON(t, srv, http.MethodPost, "/api/v1/folders", map[string]any{"path": "/shared"}, ownerHdr, nil)
		// Scoped web session MUST be rejected from paths outside its grant (/shared read-only).
		if r := doJSON(t, srv, http.MethodGet, "/api/v1/entries?path=/private", nil, nil, joinedCookies); r.Code != http.StatusForbidden {
			t.Errorf("joined web session GET /entries?path=/private: want 403, got %d", r.Code)
		}
		if r := doJSON(t, srv, http.MethodGet, "/api/v1/entries?path=/shared", nil, nil, joinedCookies); r.Code != http.StatusOK {
			t.Errorf("joined web session GET /entries?path=/shared: want 200, got %d", r.Code)
		}
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/folders", map[string]any{"path": "/shared/nope"}, joinedCSRF, joinedCookies); r.Code != http.StatusForbidden {
			t.Errorf("joined web session mkdir on read-only /shared: want 403, got %d", r.Code)
		}
		// Revoking the joined device token MUST immediately invalidate its web session.
		if r := doJSON(t, srv, http.MethodDelete, "/api/v1/tokens/"+joinedOut.TokenID, nil, ownerHdr, nil); r.Code != http.StatusOK {
			t.Fatalf("owner revoke joined token: %d %s", r.Code, r.Body.String())
		}
		if r := doJSON(t, srv, http.MethodGet, "/api/v1/onboarding/status", nil, nil, joinedCookies); r.Code != http.StatusUnauthorized {
			t.Errorf("revoked joined device web session: want 401, got %d", r.Code)
		}

		// 2. Owner mints link -> redeem once succeeds; second redeem fails.
		linkRec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link",
			map[string]any{"purpose": "open", "label": "Owner Chrome"}, ownerHdr, nil)
		if linkRec.Code != http.StatusCreated {
			t.Fatalf("owner create login link: %d %s", linkRec.Code, linkRec.Body.String())
		}
		var linkOut struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(linkRec.Body.Bytes(), &linkOut)

		redeem1 := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
			map[string]any{"code": linkOut.Code}, nil, nil)
		if redeem1.Code != http.StatusOK {
			t.Fatalf("redeem1: %d %s", redeem1.Code, redeem1.Body.String())
		}
		cookies := redeem1.Result().Cookies()
		var sessOut struct {
			CSRFToken string `json:"csrf_token"`
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(redeem1.Body.Bytes(), &sessOut)

		redeem2 := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
			map[string]any{"code": linkOut.Code}, nil, nil)
		if redeem2.Code != http.StatusUnauthorized {
			t.Errorf("second redeem of login link: want 401, got %d", redeem2.Code)
		}

		// 3. Expired login link fails (>5 min).
		expLinkRec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link",
			map[string]any{"purpose": "phone"}, ownerHdr, nil)
		var expLinkOut struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(expLinkRec.Body.Bytes(), &expLinkOut)
		now = now.Add(5*time.Minute + time.Second)
		expRedeem := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
			map[string]any{"code": expLinkOut.Code}, nil, nil)
		if expRedeem.Code != http.StatusUnauthorized {
			t.Errorf("expired login link redeem: want 401, got %d", expRedeem.Code)
		}

		// 4. Cookie-authenticated state-changing requests WITHOUT X-Onno-CSRF (or with wrong CSRF) MUST fail with 403.
		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, "/api/v1/folders", map[string]any{"path": "/csrf-test"}},
			{http.MethodPut, "/api/v1/sharing", map[string]any{"mode": "lan", "firewall_confirmed": true}},
			{http.MethodDelete, "/api/v1/sessions/" + sessOut.SessionID, nil},
		} {
			noCSRF := doJSON(t, srv, tc.method, tc.path, tc.body, nil, cookies)
			if noCSRF.Code != http.StatusForbidden {
				t.Errorf("cookie %s %s without CSRF: want 403, got %d (%s)", tc.method, tc.path, noCSRF.Code, noCSRF.Body.String())
			}
			badCSRF := doJSON(t, srv, tc.method, tc.path, tc.body, map[string]string{"X-Onno-CSRF": "wrong-token"}, cookies)
			if badCSRF.Code != http.StatusForbidden {
				t.Errorf("cookie %s %s with wrong CSRF: want 403, got %d", tc.method, tc.path, badCSRF.Code)
			}
		}

		// 5. Agent token / non-owner joined device MUST NOT be able to revoke the owner's web session.
		agentRevokeSess := doJSON(t, srv, http.MethodDelete, "/api/v1/sessions/"+sessOut.SessionID, nil, agentHdr, nil)
		if agentRevokeSess.Code != http.StatusForbidden {
			t.Errorf("REAL BUG: agent token revoked owner web session! want 403, got %d (%s)", agentRevokeSess.Code, agentRevokeSess.Body.String())
		}

		// 6. Owner revokes session with valid CSRF -> cookie immediately stops working.
		if agentRevokeSess.Code == http.StatusForbidden {
			revOK := doJSON(t, srv, http.MethodDelete, "/api/v1/sessions/"+sessOut.SessionID, nil,
				map[string]string{"X-Onno-CSRF": sessOut.CSRFToken}, cookies)
			if revOK.Code != http.StatusOK {
				t.Fatalf("owner revoke session: want 200, got %d %s", revOK.Code, revOK.Body.String())
			}
		}
		afterRev := doJSON(t, srv, http.MethodGet, "/api/v1/sessions", nil, nil, cookies)
		if afterRev.Code != http.StatusUnauthorized {
			t.Errorf("cookie after session revoke: want 401, got %d", afterRev.Code)
		}
	})

	t.Run("HostOriginSecFetchSiteProtection", func(t *testing.T) {
		srv, _, ownerTok := newPlugAndPlayEnv(t, nil)

		targets := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodGet, "/api/v1/health", ""},
			{http.MethodGet, "/api/v1/onboarding/status", ""},
			{http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_skill","arguments":{}}}`},
		}

		// DNS rebinding Host headers
		badHosts := []string{"evil.com", "evil.com:8443", "127.0.0.1.evil.com", "127.0.0.1.evil.com:8443", "localhost.evil.com", "localhost.evil.com:8443"}
		for _, target := range targets {
			for _, h := range badHosts {
				req := httptest.NewRequest(target.method, "http://127.0.0.1:8443"+target.path, strings.NewReader(target.body))
				req.Host = h
				req.Header.Set("Authorization", "Bearer "+ownerTok)
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Errorf("Host=%q on %s %s: want 403, got %d", h, target.method, target.path, rec.Code)
				}
			}
		}

		// Spoofed Origin headers
		badOrigins := []string{"http://evil.com", "https://evil.com", "null", "http://127.0.0.1.evil.com", "http://localhost.evil.com:8443"}
		for _, target := range targets {
			for _, origin := range badOrigins {
				req := httptest.NewRequest(target.method, "http://127.0.0.1:8443"+target.path, strings.NewReader(target.body))
				req.Header.Set("Origin", origin)
				req.Header.Set("Authorization", "Bearer "+ownerTok)
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Errorf("Origin=%q on %s %s: want 403, got %d", origin, target.method, target.path, rec.Code)
				}
			}
		}

		// Sec-Fetch-Site: cross-site
		for _, target := range targets {
			req := httptest.NewRequest(target.method, "http://127.0.0.1:8443"+target.path, strings.NewReader(target.body))
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Authorization", "Bearer "+ownerTok)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("Sec-Fetch-Site: cross-site on %s %s: want 403, got %d", target.method, target.path, rec.Code)
			}
		}
	})

	t.Run("AgentDestructiveBoundary", func(t *testing.T) {
		srv, _, ownerTok := newPlugAndPlayEnv(t, nil)
		ownerHdr := map[string]string{"Authorization": "Bearer " + ownerTok}

		bootRec := doJSON(t, srv, http.MethodPost, "/api/v1/agents/bootstrap",
			map[string]any{"agent_name": "BoundaryAgent"}, ownerHdr, nil)
		if bootRec.Code != http.StatusCreated {
			t.Fatalf("bootstrap agent: %d %s", bootRec.Code, bootRec.Body.String())
		}
		var bootOut struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(bootRec.Body.Bytes(), &bootOut)
		agentHdr := map[string]string{"Authorization": "Bearer " + bootOut.Secret}

		// Agent creates a file and soft-deletes it into trash so we have a real trash entry ID.
		if code := uploadFileAs(t, srv, bootOut.Secret, "/agent-trash-me.txt", "disposable"); code != http.StatusOK {
			t.Fatalf("agent upload: %d", code)
		}
		delRec := doJSON(t, srv, http.MethodDelete, "/api/v1/files?path=/agent-trash-me.txt", nil, agentHdr, nil)
		if delRec.Code != http.StatusOK {
			t.Fatalf("agent soft-delete: %d %s", delRec.Code, delRec.Body.String())
		}
		trashRec := doJSON(t, srv, http.MethodGet, "/api/v1/trash", nil, agentHdr, nil)
		if trashRec.Code != http.StatusOK {
			t.Fatalf("list trash: %d %s", trashRec.Code, trashRec.Body.String())
		}
		var trashOut struct {
			Entries []struct {
				EntryID string `json:"entry_id"`
			} `json:"entries"`
		}
		_ = json.Unmarshal(trashRec.Body.Bytes(), &trashOut)
		if len(trashOut.Entries) == 0 {
			t.Fatalf("expected trashed item, got %s", trashRec.Body.String())
		}
		trashID := trashOut.Entries[0].EntryID

		// 1. DELETE /api/v1/trash/{id} -> 403
		if r := doJSON(t, srv, http.MethodDelete, "/api/v1/trash/"+trashID, nil, agentHdr, nil); r.Code != http.StatusForbidden {
			t.Errorf("agent DELETE /api/v1/trash/{id}: want 403, got %d (%s)", r.Code, r.Body.String())
		}

		// 2. POST /api/v1/trash/empty -> 403
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/trash/empty", nil, agentHdr, nil); r.Code != http.StatusForbidden {
			t.Errorf("agent POST /api/v1/trash/empty: want 403, got %d (%s)", r.Code, r.Body.String())
		}

		// 3. PUT /api/v1/sharing -> 403
		if r := doJSON(t, srv, http.MethodPut, "/api/v1/sharing",
			map[string]any{"mode": "lan", "firewall_confirmed": true}, agentHdr, nil); r.Code != http.StatusForbidden {
			t.Errorf("agent PUT /api/v1/sharing: want 403, got %d (%s)", r.Code, r.Body.String())
		}

		// 4. POST /api/v1/agents/bootstrap -> 403
		if r := doJSON(t, srv, http.MethodPost, "/api/v1/agents/bootstrap",
			map[string]any{"agent_name": "SubAgent"}, agentHdr, nil); r.Code != http.StatusForbidden {
			t.Errorf("agent POST /api/v1/agents/bootstrap: want 403, got %d (%s)", r.Code, r.Body.String())
		}
	})
}
