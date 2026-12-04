package signaling

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/config"
	"github.com/streamcoreai/streamcore-server/internal/peer"
	"github.com/streamcoreai/streamcore-server/internal/session"
)

const restartFragment = "a=ice-ufrag:newU\r\n" +
	"a=ice-pwd:newPassword111111111\r\n" +
	"m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" +
	"a=mid:0\r\n" +
	"a=candidate:1 1 udp 2130706431 198.51.100.7 51000 typ host\r\n"

func testHandler(t *testing.T) (http.HandlerFunc, *session.Manager) {
	t.Helper()
	return testHandlerWithConfig(t, &config.Config{})
}

func testHandlerWithConfig(t *testing.T, cfg *config.Config) (http.HandlerFunc, *session.Manager) {
	t.Helper()
	sm := session.NewManager(cfg, nil, nil)
	t.Cleanup(sm.CloseAll)
	return NewWHIPHandler(sm), sm
}

func TestPostAtSessionCapacityReturns503(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.MaxSessions = 1
	h, _ := testHandlerWithConfig(t, cfg)

	if first := postOffer(t, h, ""); first.Code != http.StatusCreated {
		t.Fatalf("first POST = %d, want 201", first.Code)
	}

	second := postOffer(t, h, "")
	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST past the cap = %d, want 503", second.Code)
	}
	if second.Header().Get("Retry-After") == "" {
		t.Fatal("503 at capacity carries no Retry-After")
	}
}

func TestResumeIsExemptFromTheSessionCap(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.MaxSessions = 1
	h, _ := testHandlerWithConfig(t, cfg)

	first := postOffer(t, h, "")
	if first.Code != http.StatusCreated {
		t.Fatalf("first POST = %d, want 201", first.Code)
	}
	token := first.Header().Get("X-Resume-Token")
	if token == "" {
		t.Fatal("no resume token issued")
	}

	// The server is full, but this client is reattaching to a session that is
	// already counted — refusing it would turn every recovery at capacity
	// into a lost conversation.
	resumed := postOffer(t, h, "?resume="+token)
	if resumed.Code != http.StatusCreated {
		t.Fatalf("resume at capacity = %d, want 201", resumed.Code)
	}
	if got := resumed.Header().Get("X-Resume-Status"); got != "resumed" {
		t.Fatalf("X-Resume-Status = %q, want \"resumed\"", got)
	}
}

func patch(t *testing.T, h http.HandlerFunc, path, contentType, ifMatch, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestPatchWithoutSessionID(t *testing.T) {
	h, _ := testHandler(t)
	rec := patch(t, h, "/whip", peer.ICEFragmentContentType, "", restartFragment)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestPatchRejectsWrongContentType(t *testing.T) {
	h, sm := testHandler(t)
	sm.GetOrCreate("s1")

	rec := patch(t, h, "/whip/s1", "application/sdp", "", restartFragment)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415", rec.Code)
	}
	if got := rec.Header().Get("Accept-Patch"); got != peer.ICEFragmentContentType {
		t.Fatalf("Accept-Patch = %q, want %q", got, peer.ICEFragmentContentType)
	}
}

func TestPatchUnknownSession(t *testing.T) {
	h, _ := testHandler(t)
	rec := patch(t, h, "/whip/nope", peer.ICEFragmentContentType, "", restartFragment)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestPatchStaleIfMatchIsRejected(t *testing.T) {
	h, sm := testHandler(t)
	s := sm.GetOrCreate("s1")

	// The client is patching the ICE session that a previous restart replaced.
	s.RotateETag()

	rec := patch(t, h, "/whip/s1", peer.ICEFragmentContentType, `"s1"`, restartFragment)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("status = %d, want 412", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != s.ETag() {
		t.Fatalf("ETag = %q, want the current %q", got, s.ETag())
	}
}

func TestPatchMatchingIfMatchPassesThePrecondition(t *testing.T) {
	h, sm := testHandler(t)
	s := sm.GetOrCreate("s1")

	// No peer was ever added, so this stops at the peer lookup — the point is
	// that a matching ETag does not trip the precondition.
	rec := patch(t, h, "/whip/s1", peer.ICEFragmentContentType, s.ETag(), restartFragment)
	if rec.Code == http.StatusPreconditionFailed {
		t.Fatal("a matching If-Match was rejected")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (session has no peer)", rec.Code)
	}
}

func TestPatchWildcardIfMatchPassesThePrecondition(t *testing.T) {
	h, sm := testHandler(t)
	s := sm.GetOrCreate("s1")
	s.RotateETag()

	rec := patch(t, h, "/whip/s1", peer.ICEFragmentContentType, "*", restartFragment)
	if rec.Code == http.StatusPreconditionFailed {
		t.Fatal("If-Match: * was rejected")
	}
}

func TestPatchTrickleOnlyIsDeclined(t *testing.T) {
	h, sm := testHandler(t)
	s := sm.GetOrCreate("s1")
	if _, err := s.AddPeer("s1", session.PeerOptions{}); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}

	// Candidates but no credentials: a trickle update. Trickle ICE is optional
	// per RFC 9725 §4.4.1 and 405 is how a server declines it.
	trickle := "m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" +
		"a=mid:0\r\n" +
		"a=candidate:1 1 udp 2130706431 198.51.100.7 51000 typ host\r\n"

	rec := patch(t, h, "/whip/s1", peer.ICEFragmentContentType, "", trickle)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Accept-Patch"); got != peer.ICEFragmentContentType {
		t.Fatalf("Accept-Patch = %q, want %q", got, peer.ICEFragmentContentType)
	}
}

func TestPatchOnPeerWithoutNegotiation(t *testing.T) {
	h, sm := testHandler(t)
	s := sm.GetOrCreate("s1")
	if _, err := s.AddPeer("s1", session.PeerOptions{}); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}

	// A well-formed restart against a peer that never completed offer/answer
	// has nothing to restart, which is a conflict rather than a server fault.
	rec := patch(t, h, "/whip/s1", peer.ICEFragmentContentType, "", restartFragment)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
}

func TestOptionsAdvertisesICERestart(t *testing.T) {
	h, _ := testHandler(t)
	req := httptest.NewRequest(http.MethodOptions, "/whip", nil)
	rec := httptest.NewRecorder()
	h(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Accept-Post"); got != "application/sdp" {
		t.Fatalf("Accept-Post = %q", got)
	}
	if got := rec.Header().Get("Accept-Patch"); got != peer.ICEFragmentContentType {
		t.Fatalf("Accept-Patch = %q, want %q", got, peer.ICEFragmentContentType)
	}
}

func TestDeleteStaysIdempotent(t *testing.T) {
	h, sm := testHandler(t)
	sm.GetOrCreate("s1")

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodDelete, "/whip/s1", nil)
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("DELETE #%d status = %d, want 200", i+1, rec.Code)
		}
	}
}

func TestUnsupportedMethodStillReturns405(t *testing.T) {
	h, _ := testHandler(t)
	req := httptest.NewRequest(http.MethodPut, "/whip/s1", nil)
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// postOffer drives the POST path with a minimal offer. The offer is not
// negotiable, so these assert on the resume protocol around it, not on media.
func postOffer(t *testing.T, h http.HandlerFunc, query string) *httptest.ResponseRecorder {
	t.Helper()
	offer := "v=0\r\n" +
		"o=- 1 2 IN IP4 127.0.0.1\r\n" +
		"s=-\r\n" +
		"t=0 0\r\n" +
		"a=group:BUNDLE 0\r\n" +
		"m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" +
		"c=IN IP4 0.0.0.0\r\n" +
		"a=mid:0\r\n" +
		"a=ice-ufrag:testUfrag\r\n" +
		"a=ice-pwd:testPasswordAtLeast22Chars\r\n" +
		"a=fingerprint:sha-256 " +
		"11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:" +
		"11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00\r\n" +
		"a=setup:actpass\r\n" +
		"a=rtpmap:111 opus/48000/2\r\n" +
		"a=sendrecv\r\n"
	req := httptest.NewRequest(http.MethodPost, "/whip"+query, strings.NewReader(offer))
	req.Header.Set("Content-Type", "application/sdp")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestPostIssuesAResumeToken(t *testing.T) {
	h, _ := testHandler(t)
	rec := postOffer(t, h, "")

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Resume-Status"); got != "new" {
		t.Fatalf("X-Resume-Status = %q, want \"new\"", got)
	}
	token := rec.Header().Get("X-Resume-Token")
	if token == "" {
		t.Fatal("no X-Resume-Token on a fresh session")
	}
	// The token must not be derivable from the session URL, which is public.
	sessionID := strings.TrimPrefix(rec.Header().Get("Location"), "/whip/")
	if token == sessionID {
		t.Fatal("resume token equals the session ID")
	}
}

func TestResumeReattachesToTheSameSession(t *testing.T) {
	h, sm := testHandler(t)

	first := postOffer(t, h, "")
	token := first.Header().Get("X-Resume-Token")
	original := strings.TrimPrefix(first.Header().Get("Location"), "/whip/")

	second := postOffer(t, h, "?resume="+token)
	if second.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", second.Code)
	}
	if got := second.Header().Get("X-Resume-Status"); got != "resumed" {
		t.Fatalf("X-Resume-Status = %q, want \"resumed\"", got)
	}
	// Same session URL — the conversation, not just the transport, continues.
	if got := strings.TrimPrefix(second.Header().Get("Location"), "/whip/"); got != original {
		t.Fatalf("resumed into session %q, want the original %q", got, original)
	}
	if sm.Get(original) == nil {
		t.Fatal("the original session is gone after a resume")
	}
	// A fresh token is issued so the spent one cannot be replayed.
	if next := second.Header().Get("X-Resume-Token"); next == "" || next == token {
		t.Fatalf("expected a rotated resume token, got %q", next)
	}
}

func TestExpiredResumeTokenStartsANewSessionAndSaysSo(t *testing.T) {
	h, _ := testHandler(t)

	first := postOffer(t, h, "")
	original := strings.TrimPrefix(first.Header().Get("Location"), "/whip/")

	// A redial with a token the server no longer knows must still produce a
	// working call — but must never pretend the conversation survived.
	rec := postOffer(t, h, "?resume=stale-token-that-was-never-issued")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if got := rec.Header().Get("X-Resume-Status"); got != "expired" {
		t.Fatalf("X-Resume-Status = %q, want \"expired\"", got)
	}
	if got := strings.TrimPrefix(rec.Header().Get("Location"), "/whip/"); got == original {
		t.Fatal("an unknown token reattached to an existing session")
	}
}

func TestSpentResumeTokenCannotBeReplayed(t *testing.T) {
	h, _ := testHandler(t)

	first := postOffer(t, h, "")
	token := first.Header().Get("X-Resume-Token")

	if got := postOffer(t, h, "?resume="+token).Header().Get("X-Resume-Status"); got != "resumed" {
		t.Fatalf("first resume: X-Resume-Status = %q, want \"resumed\"", got)
	}
	// Replaying it must not grant a second attachment to a live conversation.
	if got := postOffer(t, h, "?resume="+token).Header().Get("X-Resume-Status"); got != "expired" {
		t.Fatalf("replayed token: X-Resume-Status = %q, want \"expired\"", got)
	}
}

func TestResumeRetiresThePreDropETag(t *testing.T) {
	h, _ := testHandler(t)

	first := postOffer(t, h, "")
	oldETag := first.Header().Get("ETag")
	token := first.Header().Get("X-Resume-Token")

	second := postOffer(t, h, "?resume="+token)
	newETag := second.Header().Get("ETag")

	// The conversation carried over; the ICE session did not. A PATCH still
	// carrying the pre-drop tag is aimed at a peer that no longer exists.
	if newETag == oldETag {
		t.Fatalf("ETag %q survived the resume", newETag)
	}

	rec := patch(t, h, second.Header().Get("Location"), peer.ICEFragmentContentType, oldETag, restartFragment)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale ETag after a resume: status = %d, want 412", rec.Code)
	}
}

// A browser never sends the hint, so the default must be "echo already
// cancelled" — anything else would arm the echo bound against sessions whose
// audio getUserMedia already cleaned.
func TestPeerOptionsFromQuery(t *testing.T) {
	cases := []struct {
		query     string
		direction string
		aecAbsent bool
	}{
		{"", "", false},
		{"?direction=outbound", "outbound", false},
		{"?aec=none", "", true},
		{"?direction=inbound&aec=none", "inbound", true},
		{"?aec=upstream", "", false},
		{"?aec=", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/whip"+c.query, nil)
		got := peerOptionsFrom(r)
		if got.Direction != c.direction || got.AECAbsent != c.aecAbsent {
			t.Errorf("%q: got %+v, want direction=%q aecAbsent=%v",
				c.query, got, c.direction, c.aecAbsent)
		}
	}
}

// withGrant stands in for the JWT middleware, which is what puts a verified
// token's grant on the request.
func withGrant(h http.HandlerFunc, grant TokenGrant) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r.WithContext(WithTokenGrant(r.Context(), grant)))
	}
}

func singleUse(id string) TokenGrant {
	return TokenGrant{ID: id, Expires: time.Now().Add(time.Hour)}
}

func TestSingleUseTokenOpensOneSession(t *testing.T) {
	h, _ := testHandler(t)
	h = withGrant(h, singleUse("jti-1"))

	if first := postOffer(t, h, ""); first.Code != http.StatusCreated {
		t.Fatalf("first POST = %d, want 201", first.Code)
	}
	if second := postOffer(t, h, ""); second.Code != http.StatusForbidden {
		t.Fatalf("second POST on the same token = %d, want 403", second.Code)
	}
}

// The token is spent on opening the session, not on keeping it.
func TestSingleUseTokenStillResumesItsOwnSession(t *testing.T) {
	h, _ := testHandler(t)
	h = withGrant(h, singleUse("jti-1"))

	first := postOffer(t, h, "")
	resume := first.Header().Get("X-Resume-Token")

	second := postOffer(t, h, "?resume="+resume)
	if second.Code != http.StatusCreated {
		t.Fatalf("resume = %d, want 201: %s", second.Code, second.Body.String())
	}
	if got := second.Header().Get("X-Resume-Status"); got != "resumed" {
		t.Fatalf("X-Resume-Status = %q, want \"resumed\"", got)
	}
}

// A resume token that no longer works must not be a way round the limit.
func TestSingleUseTokenCannotFallBackToANewSession(t *testing.T) {
	h, _ := testHandler(t)
	h = withGrant(h, singleUse("jti-1"))

	postOffer(t, h, "")
	rec := postOffer(t, h, "?resume=stale-token-that-was-never-issued")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestSingleUseTokenIsNotSpentWhenTheServerIsFull(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.MaxSessions = 1
	h, sm := testHandlerWithConfig(t, cfg)

	occupant := postOffer(t, h, "")
	limited := withGrant(h, singleUse("jti-1"))
	if rec := postOffer(t, limited, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST at capacity = %d, want 503", rec.Code)
	}

	sm.Remove(strings.TrimPrefix(occupant.Header().Get("Location"), "/whip/"))
	if rec := postOffer(t, limited, ""); rec.Code != http.StatusCreated {
		t.Fatalf("retry with the same token = %d, want 201", rec.Code)
	}
}

func TestRedialAfterTheTimeLimitIsRefused(t *testing.T) {
	h, sm := testHandler(t)

	first := postOffer(t, h, "")
	if first.Code != http.StatusCreated {
		t.Fatalf("first POST = %d, want 201", first.Code)
	}
	id := strings.TrimPrefix(first.Header().Get("Location"), "/whip/")
	resume := first.Header().Get("X-Resume-Token")

	// Started here and not through the token: answering an offer takes longer
	// than any limit short enough to wait out in a test.
	sm.LimitSession(sm.Get(id), 10*time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for sm.Get(id) != nil {
		if time.Now().After(deadline) {
			t.Fatal("session outlived its time limit")
		}
		time.Sleep(5 * time.Millisecond)
	}

	rec := postOffer(t, h, "?resume="+resume)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("redial after the limit = %d, want 403", rec.Code)
	}
}

func TestTokenLimitStartsTheSessionClock(t *testing.T) {
	h, sm := testHandler(t)
	limited := withGrant(h, TokenGrant{MaxSession: 10 * time.Millisecond})

	// The limit is shorter than the POST, so the session is gone by the time
	// the answer comes back.
	first := postOffer(t, limited, "")
	id := strings.TrimPrefix(first.Header().Get("Location"), "/whip/")

	deadline := time.Now().Add(2 * time.Second)
	for sm.Get(id) != nil {
		if time.Now().After(deadline) {
			t.Fatal("the token's limit never closed the session")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSessionWithoutAGrantHasNoLimit(t *testing.T) {
	h, sm := testHandler(t)

	first := postOffer(t, h, "")
	id := strings.TrimPrefix(first.Header().Get("Location"), "/whip/")

	time.Sleep(40 * time.Millisecond)
	if sm.Get(id) == nil {
		t.Fatal("a session with no limit was closed")
	}
}

func TestSessionThatEndsMidOfferGetsNoResumeToken(t *testing.T) {
	_, sm := testHandler(t)
	s := sm.GetOrCreate("ended-early")
	sm.Remove("ended-early")

	if token := sm.IssueResumeToken(s); token != "" {
		t.Fatalf("issued resume token %q for a session that is already closed", token)
	}
}

func hookedHandler(t *testing.T, hooks session.Hooks) (http.HandlerFunc, *session.Manager) {
	t.Helper()
	h, sm := testHandler(t)
	sm.SetHooks(hooks)
	return h, sm
}

func TestResolveSeesTheCaller(t *testing.T) {
	var seen session.Request
	h, _ := hookedHandler(t, session.Hooks{
		Resolve: func(_ context.Context, req session.Request) (*session.Setup, error) {
			seen = req
			return nil, nil
		},
	})
	identified := func(w http.ResponseWriter, r *http.Request) {
		ctx := WithResourceID(r.Context(), "user-7")
		ctx = WithClaims(ctx, map[string]any{"workspace": "acme"})
		h(w, r.WithContext(ctx))
	}

	if rec := postOffer(t, identified, "?agent=front-desk"); rec.Code != http.StatusCreated {
		t.Fatalf("POST = %d, want 201", rec.Code)
	}
	if seen.ResourceID != "user-7" || seen.Claims["workspace"] != "acme" || seen.Query.Get("agent") != "front-desk" {
		t.Fatalf("resolve saw %+v", seen)
	}
}

func TestRefusalReachesTheClientAndOpensNothing(t *testing.T) {
	h, sm := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			return nil, &session.Refusal{Status: http.StatusPaymentRequired, Message: "out of minutes"}
		},
	})

	rec := postOffer(t, h, "")
	if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "out of minutes") {
		t.Fatalf("POST = %d %q, want 402 with the refusal's message", rec.Code, rec.Body.String())
	}
	if sm.Count() != 0 {
		t.Fatal("a refused caller was given a session")
	}
}

func TestRefusalWithoutAUsableStatusIsForbidden(t *testing.T) {
	h, _ := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			return nil, &session.Refusal{Message: "no"}
		},
	})
	if rec := postOffer(t, h, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("POST = %d, want 403", rec.Code)
	}
}

func TestResolveFailureIsNotShownToTheClient(t *testing.T) {
	h, sm := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			return nil, errors.New("pq: password authentication failed for user billing")
		},
	})

	rec := postOffer(t, h, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("POST = %d, want 502", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("the hook's own error leaked to the client: %q", rec.Body.String())
	}
	if sm.Count() != 0 {
		t.Fatal("a session was created although its setup failed")
	}
}

func TestRefusalDoesNotSpendASingleUseToken(t *testing.T) {
	refuse := true
	h, _ := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			if refuse {
				return nil, &session.Refusal{Status: http.StatusPaymentRequired, Message: "out of minutes"}
			}
			return nil, nil
		},
	})
	limited := withGrant(h, singleUse("jti-1"))

	if rec := postOffer(t, limited, ""); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("refused POST = %d, want 402", rec.Code)
	}
	refuse = false
	if rec := postOffer(t, limited, ""); rec.Code != http.StatusCreated {
		t.Fatalf("retry after topping up = %d, want 201", rec.Code)
	}
}

func TestResolveIsNotAskedAgainOnResume(t *testing.T) {
	asked := 0
	h, _ := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			asked++
			return nil, nil
		},
	})

	first := postOffer(t, h, "")
	second := postOffer(t, h, "?resume="+first.Header().Get("X-Resume-Token"))
	if second.Header().Get("X-Resume-Status") != "resumed" {
		t.Fatalf("second POST did not resume: %q", second.Header().Get("X-Resume-Status"))
	}
	if asked != 1 {
		t.Fatalf("resolve was asked %d times, want 1", asked)
	}
}

func TestSetupLimitStartsTheSessionClock(t *testing.T) {
	h, sm := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			return &session.Setup{MaxSession: 10 * time.Millisecond}, nil
		},
	})

	first := postOffer(t, h, "")
	id := strings.TrimPrefix(first.Header().Get("Location"), "/whip/")
	deadline := time.Now().Add(2 * time.Second)
	for sm.Get(id) != nil {
		if time.Now().After(deadline) {
			t.Fatal("the setup's limit never closed the session")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStartAndEndAreReportedThroughTheHandler(t *testing.T) {
	var mu sync.Mutex
	var events []string
	note := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	h, _ := hookedHandler(t, session.Hooks{
		Resolve: func(context.Context, session.Request) (*session.Setup, error) {
			return &session.Setup{Metadata: map[string]string{"workspace": "acme"}}, nil
		},
		OnStart: func(info session.Info) { note("start:" + info.Metadata["workspace"]) },
		OnEnd:   func(info session.Info, stats session.Stats) { note("end:" + stats.Reason) },
	})

	first := postOffer(t, h, "")
	postOffer(t, h, "?resume="+first.Header().Get("X-Resume-Token"))

	req := httptest.NewRequest(http.MethodDelete, first.Header().Get("Location"), nil)
	h(httptest.NewRecorder(), req)

	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(events, " "); got != "start:acme end:hangup" {
		t.Fatalf("events = %q, want one start and one hangup", got)
	}
}
