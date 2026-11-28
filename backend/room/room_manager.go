package room

import (
	"backend/services"
	"backend/util"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type RoomManager struct {
	mu             sync.RWMutex
	roomRepository *RoomRepository
	placesClient   *services.PlacesClient
	rooms          map[string]*RoomConnections
	max            int
}

func NewRoomManager(max int, roomRepository *RoomRepository, placesClient *services.PlacesClient) *RoomManager {
	return &RoomManager{
		roomRepository: roomRepository,
		placesClient:   placesClient,
		rooms:          make(map[string]*RoomConnections),
		max:            max,
	}
}

func (rm *RoomManager) HandleVote(ctx context.Context, vote util.Vote) error {
	if vote.Room == "" {
		return fmt.Errorf("room is required")
	}
	if vote.Id == "" {
		return fmt.Errorf("vote id is required")
	}

	// only count ACCEPT votes
	if strings.ToUpper(vote.Result) != "ACCEPT" {
		return nil
	}

	majorityFound, err := rm.roomRepository.IncrementAcceptVote(ctx, vote.Room, vote.Id)
	if err != nil {
		return err
	}

	if majorityFound {
		rm.roomRepository.PublishMajorityFound(ctx, vote.Room, vote.Id)
	}

	return nil
}

func (rm *RoomManager) StartEventListener(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			log.Println("Stopping room event listener context done...")
			return
		default:
			pubsub, err := rm.roomRepository.SubscribeToRoomEvents(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("Failed to subscribe to room events: %v. Retrying in 2 seconds...", err)
				time.Sleep(2 * time.Second)
				continue
			}

			log.Println("Successfully subscribed to room events")
			ch := pubsub.Channel()

			for msg := range ch {
				var event RoomEvent

				err := json.Unmarshal([]byte(msg.Payload), &event)
				if err != nil {
					log.Println("invalid event:", err)
					continue
				}

				rm.handleEvent(event)
			}

			// Clean up the pubsub connection when channel closes
			_ = pubsub.Close()

			if ctx.Err() != nil {
				return
			}
			log.Println("Room event subscription channel closed unexpectedly. Reconnecting in 2 seconds...")
			time.Sleep(2 * time.Second)
		}
	}
}

func (rm *RoomManager) handleEvent(event RoomEvent) {
	switch event.Type {
	case "room_started":
		fmt.Println("Received room_started event for room:", event.Room)
		rm.BroadcastRoomStarted(event.Room)
	case "majority_found":
		fmt.Println("Received majority_found event for room:", event.Room, "voteID:", event.VoteID)
		rm.BroadcastMajorityFound(event.Room, event.VoteID)
	}
}

func (rm *RoomManager) BroadcastRoomStarted(code string) {
	rm.mu.RLock()
	roomConnections, exists := rm.rooms[code]
	rm.mu.RUnlock()

	if !exists {
		fmt.Println("No active connections for room:", code)
		return
	}

	roomConnections.BroadcastRoomStarted()
}

func (rm *RoomManager) BroadcastMajorityFound(code string, voteID string) {
	rm.mu.RLock()
	roomConnections, exists := rm.rooms[code]
	rm.mu.RUnlock()

	if !exists {
		fmt.Println("No active connections for room:", code)
		return
	}

	roomConnections.BroadcastMajorityFound(voteID)
}

func (rm *RoomManager) GenerateRoomCode() string {
	return fmt.Sprintf("%06d", rand.Intn(rm.max))
}

func (rm *RoomManager) AddRoom(ctx context.Context) (string, error) {
	for {
		code := rm.GenerateRoomCode()

		roomCreated, err := rm.roomRepository.CreateRoom(ctx, code)
		if err != nil {
			return "", err
		}

		if roomCreated {
			return code, nil
		}

		// else: collision → try again
	}
}

func (rm *RoomManager) StartRoom(ctx context.Context, code string, filters util.Filters) (bool, error) {
	started, err := rm.roomRepository.CheckIfRoomStarted(ctx, code)
	if err != nil {
		return false, err
	}
	if started {
		return false, fmt.Errorf("room already started")
	}

	cards, nextPageToken, err := rm.placesClient.FetchCards(filters, "")
	if err != nil {
		return false, fmt.Errorf("failed to fetch places: %w", err)
	}

	if len(cards) == 0 {
		return false, fmt.Errorf("no places found within the specified area")
	}

	// The repository rechecks existence and started state atomically: either
	// may change while the external Places request is in flight.
	err = rm.roomRepository.StartRoom(ctx, code, cards, nextPageToken)
	if err != nil {
		return false, err
	}

	return true, nil
}

func (rm *RoomManager) ValidateRoomJoin(ctx context.Context, code string) (bool, error) {
	started, err := rm.roomRepository.CheckIfRoomStarted(ctx, code)
	if err != nil {
		return false, err
	}
	if started {
		return false, nil
	}

	return true, nil
}

func (rm *RoomManager) RegisterConn(ctx context.Context, code string, conn *websocket.Conn) error {
	exists, err := rm.roomRepository.CheckIfRoomExists(ctx, code)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("room not found")
	}

	rm.mu.Lock()
	roomConnections, exists := rm.rooms[code]
	if !exists {
		roomConnections = NewRoomConnections()
		rm.rooms[code] = roomConnections
	}
	rm.mu.Unlock()

	roomConnections.Add(conn)

	_, err = rm.roomRepository.IncrementRoomClientCount(ctx, code)
	return err
}

func (rm *RoomManager) UnregisterConn(ctx context.Context, code string, conn *websocket.Conn) {
	rm.mu.RLock()
	roomConnections, exists := rm.rooms[code]
	rm.mu.RUnlock()

	if !exists {
		return
	}

	roomConnections.Remove(conn)
	_, _ = rm.roomRepository.DecrementRoomClientCount(ctx, code)
}

func (rm *RoomManager) GetRoomCards(ctx context.Context, code string) ([]util.Card, error) {
	return rm.roomRepository.GetRoomCards(ctx, code)
}

func (rm *RoomManager) GetPhotoURL(photoName string) (string, error) {
	photoURL, err := rm.placesClient.GetPhotoURL(photoName)
	if err != nil {
		return "", err
	}

	return photoURL, nil
}
