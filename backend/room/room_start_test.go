package room

import (
	"backend/services"
	"backend/util"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// Use a real Redis process to exercise Lua atomicity, expiration, and Pub/Sub.
// No developer Redis instance is needed or modified.
func newRoomTestRepository(t *testing.T) (*RoomRepository, *redis.Client) {
	t.Helper()
	binary, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("redis-server is required for room integration tests")
	}

	// Keep the Unix socket path short enough for macOS's socket path limit.
	dir, err := os.MkdirTemp("", "wepick-redis-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "redis.sock")
	var output bytes.Buffer
	cmd := exec.Command(binary, "--port", "0", "--unixsocket", socket,
		"--save", "", "--appendonly", "no", "--dir", dir)
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start Redis: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	rdb := redis.NewClient(&redis.Options{
		Network: "unix", Addr: socket, MaxRetries: -1,
		DialTimeout: 100 * time.Millisecond,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := rdb.Ping(context.Background()).Err(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			// Stop the process before reading its output buffer.
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("Redis did not start: %s", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	return NewRoomRepository(rdb), rdb
}

func subscribeToRoomTestEvents(t *testing.T, repo *RoomRepository) <-chan *redis.Message {
	t.Helper()
	pubsub, err := repo.SubscribeToRoomEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pubsub.Close() })
	return pubsub.Channel()
}

func requireNoRoomTestEvent(t *testing.T, events <-chan *redis.Message) {
	t.Helper()
	select {
	case event := <-events:
		t.Fatalf("unexpected room event: %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStartRoomCommitsDeckBeforeEventAndPreservesTTL(t *testing.T) {
	repo, rdb := newRoomTestRepository(t)
	ctx := context.Background()
	code := "123456"
	if _, err := repo.CreateRoom(ctx, code); err != nil {
		t.Fatal(err)
	}
	if err := rdb.PExpire(ctx, roomKey(code), time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	before, err := rdb.PTTL(ctx, roomKey(code)).Result()
	if err != nil {
		t.Fatal(err)
	}
	events := subscribeToRoomTestEvents(t, repo)
	cards := []util.Card{{ID: "place-one", Title: "First place"}}
	if err := repo.StartRoom(ctx, code, cards, "next-page"); err != nil {
		t.Fatal(err)
	}

	select {
	case message := <-events:
		var event RoomEvent
		if err := json.Unmarshal([]byte(message.Payload), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type != "room_started" || event.Room != code {
			t.Fatalf("unexpected event: %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("room-start event was not published")
	}

	gotCards, err := repo.GetRoomCards(ctx, code)
	if err != nil || !reflect.DeepEqual(gotCards, cards) {
		t.Fatalf("cards after event = %+v, %v; want %+v", gotCards, err, cards)
	}
	token, err := repo.GetPageToken(ctx, code)
	if err != nil || token != "next-page" {
		t.Fatalf("token after event = %q, %v", token, err)
	}
	started, err := repo.CheckIfRoomStarted(ctx, code)
	if err != nil || !started {
		t.Fatalf("started after event = %v, %v", started, err)
	}
	after, err := rdb.PTTL(ctx, roomKey(code)).Result()
	if err != nil || after <= 0 || after > before {
		t.Fatalf("TTL changed from %v to %v: %v", before, after, err)
	}

	// A duplicate start cannot replace the existing deck or publish again.
	if err := repo.StartRoom(ctx, code, []util.Card{{ID: "replacement"}}, "replacement"); err == nil || err.Error() != "room already started" {
		t.Fatalf("duplicate start error = %v", err)
	}
	gotCards, err = repo.GetRoomCards(ctx, code)
	if err != nil || !reflect.DeepEqual(gotCards, cards) {
		t.Fatalf("duplicate start changed cards: %+v, %v", gotCards, err)
	}
	token, err = repo.GetPageToken(ctx, code)
	if err != nil || token != "next-page" {
		t.Fatalf("duplicate start changed page token: %q, %v", token, err)
	}
	requireNoRoomTestEvent(t, events)
}

func TestStartRoomDoesNotRecreateMissingOrExpiredRoom(t *testing.T) {
	repo, rdb := newRoomTestRepository(t)
	ctx := context.Background()
	events := subscribeToRoomTestEvents(t, repo)
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired=%v", expired), func(t *testing.T) {
			code := "654321"
			if expired {
				if _, err := repo.CreateRoom(ctx, code); err != nil {
					t.Fatal(err)
				}
				if err := rdb.ExpireAt(ctx, roomKey(code), time.Now().Add(-time.Second)).Err(); err != nil {
					t.Fatal(err)
				}
			}
			if err := repo.StartRoom(ctx, code, []util.Card{{ID: "place-one"}}, "next-page"); err == nil || err.Error() != "room not found" {
				t.Fatalf("missing room start error = %v", err)
			}
			exists, err := repo.CheckIfRoomExists(ctx, code)
			if err != nil || exists {
				t.Fatalf("missing room was recreated: exists=%v, err=%v", exists, err)
			}
			requireNoRoomTestEvent(t, events)
		})
	}
}

type roomTestRoundTripper func(*http.Request) (*http.Response, error)

func (transport roomTestRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestStartRoomRechecksRoomAfterPlacesRequest(t *testing.T) {
	repo, rdb := newRoomTestRepository(t)
	ctx := context.Background()
	code := "234567"
	if _, err := repo.CreateRoom(ctx, code); err != nil {
		t.Fatal(err)
	}
	events := subscribeToRoomTestEvents(t, repo)
	places := services.NewPlacesClient("test-key")
	places.HTTPClient.Transport = roomTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		// Simulate the room expiring while Google is returning its results.
		if err := rdb.ExpireAt(ctx, roomKey(code), time.Now().Add(-time.Second)).Err(); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"places":[{"id":"place-one","location":{"latitude":1.3,"longitude":103.8}}]}`)),
			Header:     make(http.Header),
		}, nil
	})
	manager := NewRoomManager(1_000_000, repo, places)
	started, err := manager.StartRoom(ctx, code, util.Filters{
		Latitude: 1.3, Longitude: 103.8, Radius: 8000, Category: "restaurant",
	})
	if started || err == nil || err.Error() != "room not found" {
		t.Fatalf("start after room expiration = %v, %v", started, err)
	}
	if exists, err := repo.CheckIfRoomExists(ctx, code); err != nil || exists {
		t.Fatalf("room was recreated: exists=%v, err=%v", exists, err)
	}
	requireNoRoomTestEvent(t, events)
}

func TestStartRoomRejectsInvalidStateBeforePlacesRequest(t *testing.T) {
	repo, _ := newRoomTestRepository(t)
	ctx := context.Background()
	code := "345678"
	if _, err := repo.CreateRoom(ctx, code); err != nil {
		t.Fatal(err)
	}
	if err := repo.StartRoom(ctx, code, []util.Card{{ID: "place-one"}}, ""); err != nil {
		t.Fatal(err)
	}
	// A nil Places client also proves that these failures skip the API call.
	manager := NewRoomManager(1_000_000, repo, nil)
	for _, tc := range []struct {
		code string
		want string
	}{{"missing", "room not found"}, {code, "room already started"}} {
		started, err := manager.StartRoom(ctx, tc.code, util.Filters{})
		if started || err == nil || err.Error() != tc.want {
			t.Fatalf("start %q = %v, %v; want %q", tc.code, started, err, tc.want)
		}
	}
}
