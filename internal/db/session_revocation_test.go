package db

import (
	"testing"
	"time"
)

func TestSessionRevocationCannotCrossUserBoundary(t *testing.T) {
	database := openTestDB(t)
	for _, id := range []string{"alice", "bob"} {
		if err := database.CreateUser(User{ID: id, Username: id, Role: "viewer"}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateSession(Session{ID: id + "-session", UserID: id, TokenHash: id + "-hash", IPAddress: "2001:db8::1", ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
			t.Fatal(err)
		}
	}
	if deleted, err := database.DeleteUserSession("alice", "bob-session"); err != nil || deleted {
		t.Fatalf("cross-user deletion: %v %v", deleted, err)
	}
	if deleted, err := database.DeleteUserSession("bob", "bob-session"); err != nil || !deleted {
		t.Fatalf("own deletion: %v %v", deleted, err)
	}
	sessions, err := database.ListActiveUserSessions("alice")
	if err != nil || len(sessions) != 1 || sessions[0].IPAddress != "2001:db8::1" {
		t.Fatalf("other session affected: %v %v", sessions, err)
	}
}
