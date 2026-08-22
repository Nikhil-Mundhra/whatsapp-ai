package bridge

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	waLog "go.mau.fi/whatsmeow/util/log"
)

func TestSecurity_PathTraversalTenantHash(t *testing.T) {
	logger := waLog.Stdout("TestSecurity", "ERROR", true)
	manager := NewTenantManager(logger)
	handler := ConnectionsHandler(manager)

	maliciousHashes := []string{
		"..",
		"../..",
		"..%2F..",
		"..%2F..%2Fetc%2Fpasswd",
		"bad$hash",
		"hash%20with%20spaces",
		"invalid!hash@chars",
	}

	for _, badHash := range maliciousHashes {
		req := httptest.NewRequest(http.MethodGet, "/api/connections/"+badHash+"/status", nil)
		w := httptest.NewRecorder()
		handler(w, req)

		if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
			t.Errorf("Expected 400 or 404 for malicious hash %q, got HTTP %d", badHash, w.Code)
		}
	}
}

func TestStore_GetRecentMessages_OriginAndChatFiltering(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_bridge_store_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	dbPath := filepath.Join(tempDir, "messages.db")
	store, err := NewMessageStore(dbPath)
	if err != nil {
		t.Fatalf("Failed to create message store: %v", err)
	}
	defer store.db.Close()

	// Seed chats
	store.StoreChat("chat1@s.whatsapp.net", "Alice", time.Now())
	store.StoreChat("chat2@s.whatsapp.net", "Bob", time.Now())

	// Store messages with different origins
	now := time.Now()
	store.StoreMessage("m1", "chat1@s.whatsapp.net", "chat1@s.whatsapp.net", "Hello from Alice", "", now.Add(-10*time.Second), false, "", "", "", nil, nil, nil, 0, "remote")
	store.StoreMessage("m2", "chat1@s.whatsapp.net", "owner@s.whatsapp.net", "AI Takeover reply to Alice", "", now.Add(-8*time.Second), true, "", "", "", nil, nil, nil, 0, "ai")
	store.StoreMessage("m3", "chat2@s.whatsapp.net", "chat2@s.whatsapp.net", "Hello from Bob", "", now.Add(-5*time.Second), false, "", "", "", nil, nil, nil, 0, "remote")
	store.StoreMessage("m4", "chat2@s.whatsapp.net", "owner@s.whatsapp.net", "Manual text to Bob", "", now.Add(-2*time.Second), true, "", "", "", nil, nil, nil, 0, "phone")

	// 1. Test fetching all recent messages
	allMsgs, err := store.GetRecentMessages(10)
	if err != nil {
		t.Fatalf("GetRecentMessages error: %v", err)
	}
	if len(allMsgs) != 4 {
		t.Fatalf("Expected 4 messages, got %d", len(allMsgs))
	}

	// Verify ID and Origin are present
	for _, m := range allMsgs {
		id, ok := m["id"].(string)
		if !ok || id == "" {
			t.Errorf("Expected valid message id, got: %v", m["id"])
		}
		origin, ok := m["origin"].(string)
		if !ok || origin == "" {
			t.Errorf("Expected valid origin, got: %v", m["origin"])
		}
		if id == "m2" {
			if isAi, ok := m["isAi"].(bool); !ok || !isAi {
				t.Errorf("Expected m2 to have isAi=true, got: %v", m["isAi"])
			}
		}
	}

	// 2. Test chat filtering for chat1
	chat1Msgs, err := store.GetRecentMessagesForChat("chat1@s.whatsapp.net", 10)
	if err != nil {
		t.Fatalf("GetRecentMessagesForChat error: %v", err)
	}
	if len(chat1Msgs) != 2 {
		t.Fatalf("Expected 2 messages for chat1, got %d", len(chat1Msgs))
	}
	if chat1Msgs[0]["id"] != "m2" || chat1Msgs[1]["id"] != "m1" {
		t.Errorf("Expected messages m2, m1 for chat1, got: %v, %v", chat1Msgs[0]["id"], chat1Msgs[1]["id"])
	}
}

func TestStore_Concurrency_ParallelReadsAndWrites(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_bridge_concurrent_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	dbPath := filepath.Join(tempDir, "messages.db")
	store, err := NewMessageStore(dbPath)
	if err != nil {
		t.Fatalf("Failed to create message store: %v", err)
	}
	defer store.db.Close()

	chatJID := "test_concurrent@s.whatsapp.net"
	store.StoreChat(chatJID, "Concurrent Contact", time.Now())

	const numGoroutines = 20
	const numOpsPerGoroutine = 25
	var wg sync.WaitGroup

	// Launch concurrent writers
	for g := 0; g < numGoroutines; g++ {
		wg.Add(1)
		go func(routineID int) {
			defer wg.Done()
			for i := 0; i < numOpsPerGoroutine; i++ {
				msgID := fmt.Sprintf("msg_g%d_%d", routineID, i)
				origin := "remote"
				if i%2 == 0 {
					origin = "ai"
				}
				_ = store.StoreMessage(
					msgID,
					chatJID,
					chatJID,
					fmt.Sprintf("Message payload %d from goroutine %d", i, routineID),
					"",
					time.Now(),
					false,
					"",
					"",
					"",
					nil,
					nil,
					nil,
					0,
					origin,
				)
			}
		}(g)
	}

	// Launch concurrent readers
	for g := 0; g < numGoroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < numOpsPerGoroutine; i++ {
				_, _ = store.GetRecentMessagesForChat(chatJID, 20)
				time.Sleep(1 * time.Millisecond)
			}
		}()
	}

	wg.Wait()

	totalMsgs, err := store.GetRecentMessagesForChat(chatJID, numGoroutines*numOpsPerGoroutine+100)
	if err != nil {
		t.Fatalf("Failed to query total messages after concurrent writes: %v", err)
	}

	expectedCount := numGoroutines * numOpsPerGoroutine
	if len(totalMsgs) != expectedCount {
		t.Fatalf("Expected %d total messages after concurrent writes, got %d", expectedCount, len(totalMsgs))
	}
}
