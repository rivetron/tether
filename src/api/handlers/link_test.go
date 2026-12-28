package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/rivetron/tether/src/internal/repository"
	"github.com/rivetron/tether/src/internal/service"
	"github.com/rivetron/tether/src/pkg/cache"
	"github.com/rivetron/tether/src/pkg/config"
	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func linkDoc() bson.D {
	return bson.D{
		{Key: "_id", Value: primitive.NewObjectID()},
		{Key: "original_url", Value: "https://example.com"},
		{Key: "short_code", Value: "abc"},
		{Key: "is_active", Value: true},
	}
}

func found(docs ...bson.D) bson.D {
	return mtest.CreateCursorResponse(0, "test.short_links", mtest.FirstBatch, docs...)
}

func count(n int) bson.D {
	return found(bson.D{{Key: "n", Value: n}})
}

func modified(doc any) bson.D {
	return bson.D{{Key: "ok", Value: 1}, {Key: "value", Value: doc}}
}

func matched(n int) bson.D {
	return bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: n}, {Key: "nModified", Value: n}}
}

func failure() bson.D {
	return mtest.CreateCommandErrorResponse(mtest.CommandError{Code: 1, Name: "InternalError", Message: "boom"})
}

func TestLinkHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const expired = `{"original_url":"https://example.com","expires_at":"2020-01-01T00:00:00Z"}`
	const cached = `{"original_url":"https://example.com"}`

	tests := []struct {
		name      string
		responses []bson.D
		cached    string
		method    string
		path      string
		body      string
		status    int
		contains  string
	}{
		{"create", []bson.D{count(0), mtest.CreateSuccessResponse()}, "", "POST", "/api/links", `{"original_url":"https://example.com"}`, 201, `"short_code"`},
		{"create malformed", nil, "", "POST", "/api/links", `{`, 400, "Invalid request format"},
		{"create invalid url", nil, "", "POST", "/api/links", `{"original_url":"nope"}`, 400, "invalid URL format"},
		{"create invalid code", nil, "", "POST", "/api/links", `{"original_url":"https://example.com","custom_code":"a-b"}`, 400, "invalid custom code"},
		{"create taken code", []bson.D{count(1)}, "", "POST", "/api/links", `{"original_url":"https://example.com","custom_code":"abc"}`, 409, "already in use"},
		{"create blocked domain", nil, "", "POST", "/api/links", `{"original_url":"https://bad.example"}`, 409, "domain not allowed"},
		{"create failure", []bson.D{failure()}, "", "POST", "/api/links", `{"original_url":"https://example.com"}`, 500, "failed to create a link"},

		{"get", []bson.D{found(linkDoc())}, "", "GET", "/api/links/abc", "", 200, "https://example.com"},
		{"get missing", []bson.D{found()}, "", "GET", "/api/links/abc", "", 404, "link not found"},
		{"get failure", []bson.D{failure()}, "", "GET", "/api/links/abc", "", 500, "Failed to get link"},

		{"update", []bson.D{found(linkDoc()), modified(linkDoc())}, "", "PUT", "/api/links/abc",
			`{"original_url":"https://example.com/b","custom_code":"abc","expires_at":"2020-01-01T00:00:00Z","is_active":true,"metadata":{"title":"t"},"custom":{"a":"b"}}`, 200, `"short_code":"abc"`},
		{"update malformed", nil, "", "PUT", "/api/links/abc", `{`, 400, "Invalid request body"},
		{"update invalid url", []bson.D{found(linkDoc())}, "", "PUT", "/api/links/abc", `{"original_url":"nope"}`, 400, "invalid URL format"},
		{"update blocked domain", []bson.D{found(linkDoc())}, "", "PUT", "/api/links/abc", `{"original_url":"https://bad.example"}`, 409, "domain not allowed"},
		{"update failure", []bson.D{failure()}, "", "PUT", "/api/links/abc", `{}`, 500, "Failed to update link"},

		{"delete", []bson.D{matched(1)}, "", "DELETE", "/api/links/abc", "", 204, ""},
		{"delete missing", []bson.D{matched(0)}, "", "DELETE", "/api/links/abc", "", 404, "link not found"},
		{"delete failure", []bson.D{failure()}, "", "DELETE", "/api/links/abc", "", 500, "Failed to delete link"},

		{"list", []bson.D{found(linkDoc()), count(1)}, "", "GET", "/api/links?limit=5&offset=0&creator_ip=10.0.0.1", "", 200, `"total":1`},
		{"list bad limit", nil, "", "GET", "/api/links?limit=101", "", 400, "Invalid limit"},
		{"list bad offset", nil, "", "GET", "/api/links?offset=-1", "", 400, "Invalid offset"},
		{"list failure", []bson.D{failure()}, "", "GET", "/api/links", "", 500, "Failed to list links"},

		{"redirect", nil, cached, "GET", "/abc", "", 302, "https://example.com"},
		{"redirect missing", []bson.D{found()}, "", "GET", "/abc", "", 404, "does not exist"},
		{"redirect expired", nil, expired, "GET", "/abc", "", 410, "has expired"},
		{"redirect failure", []bson.D{failure()}, "", "GET", "/abc", "", 500, "Failed to process request"},
	}

	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	for _, tt := range tests {
		mt.Run(tt.name, func(mt *mtest.T) {
			mt.AddMockResponses(tt.responses...)

			redis := miniredis.RunT(mt)
			if tt.cached != "" {
				if err := redis.Set(cache.LinkCacheKey("abc"), tt.cached); err != nil {
					mt.Fatal(err)
				}
			}
			client := cache.Connect(cache.Config{Addr: redis.Addr(), TTL: time.Hour})
			defer func() { _ = client.Close() }()

			// Stats stay off so that redirects do not write to the database in the background
			handler := NewLinkHandler(service.NewLinkService(repository.NewLinkRepository(mt.DB), client, &config.Config{
				App:      config.AppConfig{MaxTTL: 8760 * time.Hour, ShortCodeLen: 7},
				Cache:    config.RedisConfig{TTL: time.Hour},
				Security: config.SecurityConfig{BlockedDomains: []string{"bad.example"}},
			}))

			router := gin.New()
			router.POST("/api/links", handler.CreateLink)
			router.GET("/api/links", handler.ListLinks)
			router.GET("/api/links/:shortCode", handler.GetLink)
			router.PUT("/api/links/:shortCode", handler.UpdateLink)
			router.DELETE("/api/links/:shortCode", handler.DeleteLink)
			router.GET("/:shortCode", handler.RedirectLink)

			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))

			assert.Equal(mt, tt.status, recorder.Code)
			if tt.status == http.StatusFound {
				assert.Equal(mt, tt.contains, recorder.Header().Get("Location"))
			} else {
				assert.Contains(mt, recorder.Body.String(), tt.contains)
			}
		})
	}
}
