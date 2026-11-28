package services

import (
	"backend/util"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type placesTestTransport func(*http.Request) (*http.Response, error)

func (transport placesTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func placesTestClient(apiKey string, transport placesTestTransport) *PlacesClient {
	client := NewPlacesClient(apiKey)
	client.HTTPClient.Transport = transport
	return client
}

func placesTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func placesTestOperations() map[string]func(*PlacesClient) error {
	return map[string]func(*PlacesClient) error{
		"search": func(client *PlacesClient) error {
			_, _, err := client.FetchCards(util.Filters{Radius: 1000}, "")
			return err
		},
		"photo": func(client *PlacesClient) error {
			_, err := client.GetPhotoURL("places/example/photos/example")
			return err
		},
	}
}

func TestPlacesErrorsExposeGoogleExplanation(t *testing.T) {
	for name, call := range placesTestOperations() {
		t.Run(name, func(t *testing.T) {
			client := placesTestClient("test-api-key", func(*http.Request) (*http.Response, error) {
				return placesTestResponse(http.StatusForbidden, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"Places API (New) has not been enabled for this project."}}`), nil
			})
			err := call(client)
			if err == nil {
				t.Fatal("expected Google API failure")
			}
			for _, want := range []string{"403", "PERMISSION_DENIED", "Places API (New) has not been enabled"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not include %q", err, want)
				}
			}
		})
	}
}

func TestPlacesErrorsFallbackForUnexpectedResponses(t *testing.T) {
	for _, body := range []string{"", "<html>Bad Gateway</html>", "null", `{}`, `{"error":{"message":123}}`, strings.Repeat("x", 128*1024)} {
		for name, call := range placesTestOperations() {
			t.Run(name+"/"+http.StatusText(http.StatusBadGateway), func(t *testing.T) {
				client := placesTestClient("test-api-key", func(*http.Request) (*http.Response, error) {
					return placesTestResponse(http.StatusBadGateway, body), nil
				})
				err := call(client)
				want := "google places api returned status code: 502"
				if err == nil || err.Error() != want {
					t.Fatalf("error = %v, want %q", err, want)
				}
			})
		}
	}
}

func TestPlacesErrorsRequireConfiguredKeyBeforeSendingRequests(t *testing.T) {
	for _, key := range []string{"", " \t\n"} {
		for name, call := range placesTestOperations() {
			t.Run(name, func(t *testing.T) {
				client := placesTestClient(key, func(*http.Request) (*http.Response, error) {
					t.Fatal("request sent without configured API key")
					return nil, nil
				})
				err := call(client)
				if err == nil || err.Error() != "GOOGLE_PLACES_API_KEY is not configured" {
					t.Fatalf("error = %v, want missing-key explanation", err)
				}
			})
		}
	}
}

func TestPlacesNetworkErrorsDoNotExposeRequestURLOrKey(t *testing.T) {
	for name, call := range placesTestOperations() {
		t.Run(name, func(t *testing.T) {
			client := placesTestClient("test-secret-key", func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			})
			err := call(client)
			if err == nil || !strings.Contains(err.Error(), "connection refused") {
				t.Fatalf("error = %v, want network explanation", err)
			}
			for _, secret := range []string{"test-secret-key", "https://", "key="} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error exposes request URL or credential: %v", err)
				}
			}
		})
	}
}

func TestPlacesErrorsBoundAndRedactProviderDetails(t *testing.T) {
	for name, call := range placesTestOperations() {
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"error": map[string]string{
					"status":  strings.Repeat("S", 100),
					"message": "Rejected test-secret-key: " + strings.Repeat("x", 5000),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			client := placesTestClient("test-secret-key", func(*http.Request) (*http.Response, error) {
				return placesTestResponse(http.StatusBadRequest, string(body)), nil
			})
			err = call(client)
			if err == nil {
				t.Fatal("expected provider failure")
			}
			if strings.Contains(err.Error(), "test-secret-key") || !strings.Contains(err.Error(), "[redacted]") {
				t.Fatalf("provider credential was not redacted: %v", err)
			}
			if len(err.Error()) > 1200 {
				t.Fatalf("error is unbounded: %d bytes", len(err.Error()))
			}
		})
	}
}

func TestFetchCardsStillDecodesSuccessfulResponse(t *testing.T) {
	client := placesTestClient("test-api-key", func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("X-Goog-Api-Key") != "test-api-key" {
			t.Error("missing API key header")
		}
		return placesTestResponse(http.StatusOK, `{"places":[{"id":"example","displayName":{"text":"Example Cafe"},"location":{"latitude":1.3,"longitude":103.8}}],"nextPageToken":"next-page"}`), nil
	})
	cards, token, err := client.FetchCards(util.Filters{Latitude: 1.3, Longitude: 103.8, Radius: 1000}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].ID != "example" || cards[0].Title != "Example Cafe" || token != "next-page" {
		t.Fatalf("unexpected result: cards=%+v, token=%q", cards, token)
	}
}

func TestGetPhotoURLStillDecodesSuccessfulResponse(t *testing.T) {
	client := placesTestClient("test-api-key", func(*http.Request) (*http.Response, error) {
		return placesTestResponse(http.StatusOK, `{"photoUri":"https://example.com/photo.jpg"}`), nil
	})
	photoURL, err := client.GetPhotoURL("places/example/photos/example")
	if err != nil || photoURL != "https://example.com/photo.jpg" {
		t.Fatalf("photoURL=%q, error=%v", photoURL, err)
	}
}
