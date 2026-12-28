package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/rivetron/tether/src/internal/models"
	"github.com/rivetron/tether/src/internal/repository"
	"github.com/rivetron/tether/src/pkg/cache"
	"github.com/rivetron/tether/src/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

type fixture struct {
	service *LinkService
	redis   *miniredis.Miniredis
	config  *config.Config
}

func linkDoc(code, url string, expiresAt time.Time) bson.D {
	return bson.D{
		{Key: "_id", Value: primitive.NewObjectID()},
		{Key: "original_url", Value: url},
		{Key: "short_code", Value: code},
		{Key: "is_active", Value: true},
		{Key: "expires_at", Value: expiresAt},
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

// run executes a test against a mocked MongoDB with the given replies and an in-memory Redis
func run(mt *mtest.T, name string, responses []bson.D, test func(mt *mtest.T, f *fixture)) {
	mt.Helper()
	mt.Run(name, func(mt *mtest.T) {
		mt.AddMockResponses(responses...)

		redis := miniredis.RunT(mt)
		client := cache.Connect(cache.Config{Addr: redis.Addr(), TTL: time.Hour})
		defer func() { _ = client.Close() }()

		cfg := &config.Config{
			App:      config.AppConfig{MaxTTL: 8760 * time.Hour, ShortCodeLen: 7, EnableStats: true},
			Cache:    config.RedisConfig{TTL: time.Hour},
			Security: config.SecurityConfig{BlockedDomains: []string{"bad.example"}},
		}

		test(mt, &fixture{
			service: NewLinkService(repository.NewLinkRepository(mt.DB), client, cfg),
			redis:   redis,
			config:  cfg,
		})
	})
}

func newMock(t *testing.T) *mtest.T {
	return mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
}

func TestCreateLink(t *testing.T) {
	mt := newMock(t)
	ctx := context.Background()
	inserted := mtest.CreateSuccessResponse()

	run(mt, "generated code", []bson.D{count(0), inserted}, func(mt *mtest.T, f *fixture) {
		link, err := f.service.CreateLink(ctx, &models.CreateLinkRequest{
			OriginalURL: "https://example.com",
			Metadata:    &models.LinkMetadata{Title: "Example"},
			Custom:      map[string]string{"team": "a"},
		}, "10.0.0.1")
		require.NoError(mt, err)
		assert.Len(mt, link.ShortCode, 7)
		assert.Equal(mt, "10.0.0.1", link.CreatorIP)
		assert.Equal(mt, "Example", link.Metadata.Title)
		assert.Equal(mt, "a", link.Metadata.Custom["team"])
		assert.WithinDuration(mt, time.Now().Add(720*time.Hour), *link.ExpiresAt, time.Minute)
		assert.True(mt, f.redis.Exists(cache.LinkCacheKey(link.ShortCode)))
	})

	run(mt, "retries taken codes", []bson.D{count(1), count(0), inserted}, func(mt *mtest.T, f *fixture) {
		_, err := f.service.CreateLink(ctx, &models.CreateLinkRequest{OriginalURL: "https://example.com"}, "")
		assert.NoError(mt, err)
	})

	code, ttl := " MyCode ", 0
	run(mt, "custom code without expiry", []bson.D{count(0), inserted}, func(mt *mtest.T, f *fixture) {
		link, err := f.service.CreateLink(ctx, &models.CreateLinkRequest{
			OriginalURL: "https://example.com", CustomCode: &code, TTLHours: &ttl,
		}, "")
		require.NoError(mt, err)
		assert.Equal(mt, "mycode", link.ShortCode)
		assert.Nil(mt, link.ExpiresAt)
	})

	shortTTL := 1
	run(mt, "cache entry does not outlive the link", []bson.D{count(0), inserted}, func(mt *mtest.T, f *fixture) {
		f.config.Cache.TTL = 24 * time.Hour
		link, err := f.service.CreateLink(ctx, &models.CreateLinkRequest{
			OriginalURL: "https://example.com", TTLHours: &shortTTL,
		}, "")
		require.NoError(mt, err)
		assert.LessOrEqual(mt, f.redis.TTL(cache.LinkCacheKey(link.ShortCode)), time.Hour)
	})

	invalidCode, longTTL := "no-dashes", 9000
	rejected := []struct {
		name      string
		responses []bson.D
		request   models.CreateLinkRequest
		message   string
	}{
		{"invalid url", nil, models.CreateLinkRequest{OriginalURL: "nope"}, "invalid URL format"},
		{"blocked domain", nil, models.CreateLinkRequest{OriginalURL: "https://sub.bad.example/x"}, "domain not allowed"},
		{"invalid code", nil, models.CreateLinkRequest{OriginalURL: "https://example.com", CustomCode: &invalidCode}, "invalid custom code"},
		{"taken code", []bson.D{count(1)}, models.CreateLinkRequest{OriginalURL: "https://example.com", CustomCode: &code}, "custom code already in use"},
		{"code lookup failure", []bson.D{failure()}, models.CreateLinkRequest{OriginalURL: "https://example.com", CustomCode: &code}, "failed to check custom code availability"},
		{"generation failure", []bson.D{failure()}, models.CreateLinkRequest{OriginalURL: "https://example.com"}, "failed to generate short-code"},
		{"ttl too long", []bson.D{count(0)}, models.CreateLinkRequest{OriginalURL: "https://example.com", TTLHours: &longTTL}, "TTL exceeds maximum"},
		{"insert failure", []bson.D{count(0), failure()}, models.CreateLinkRequest{OriginalURL: "https://example.com"}, "failed to create link"},
	}
	for _, tt := range rejected {
		run(mt, tt.name, tt.responses, func(mt *mtest.T, f *fixture) {
			_, err := f.service.CreateLink(ctx, &tt.request, "")
			assert.ErrorContains(mt, err, tt.message)
		})
	}
}

func TestGetLink(t *testing.T) {
	mt := newMock(t)
	ctx := context.Background()
	doc := linkDoc("abc", "https://example.com", time.Now().Add(30*time.Minute))

	// Only one database reply is queued, so the second read must come from the cache
	run(mt, "database result is cached", []bson.D{found(doc)}, func(mt *mtest.T, f *fixture) {
		for range 2 {
			link, err := f.service.GetLink(ctx, "abc")
			require.NoError(mt, err)
			assert.Equal(mt, "https://example.com", link.OriginalURL)
		}
		assert.LessOrEqual(mt, f.redis.TTL(cache.LinkCacheKey("abc")), 30*time.Minute)
	})

	run(mt, "missing", []bson.D{found()}, func(mt *mtest.T, f *fixture) {
		_, err := f.service.GetLink(ctx, "abc")
		assert.EqualError(mt, err, "link not found")
	})

	run(mt, "expired in cache", nil, func(mt *mtest.T, f *fixture) {
		past := time.Now().Add(-time.Hour)
		key := cache.LinkCacheKey("abc")
		require.NoError(mt, f.service.cache.Set(ctx, key, models.ShortLink{ExpiresAt: &past}, time.Hour))

		_, err := f.service.GetLink(ctx, "abc")
		assert.EqualError(mt, err, "link has expired")
		assert.False(mt, f.redis.Exists(key))
	})
}

func TestUpdateLink(t *testing.T) {
	mt := newMock(t)
	ctx := context.Background()
	future := time.Now().Add(30 * time.Minute)
	current := found(linkDoc("abc", "https://example.com", future))
	setURL := func(url string) func(*models.ShortLink) error {
		return func(link *models.ShortLink) error {
			link.OriginalURL = url
			return nil
		}
	}

	updated := modified(linkDoc("abc", "https://new.example", future))
	run(mt, "success refreshes the cache", []bson.D{current, updated}, func(mt *mtest.T, f *fixture) {
		link, err := f.service.UpdateLink(ctx, "abc", setURL("https://new.example"))
		require.NoError(mt, err)
		assert.Equal(mt, "https://new.example", link.OriginalURL)
		assert.True(mt, f.redis.Exists(cache.LinkCacheKey("abc")))
	})

	expired := modified(linkDoc("abc", "https://example.com", time.Now().Add(-time.Hour)))
	run(mt, "expiring a link clears the cache", []bson.D{current, expired}, func(mt *mtest.T, f *fixture) {
		key := cache.LinkCacheKey("abc")
		require.NoError(mt, f.redis.Set(key, "{}"))
		_, err := f.service.UpdateLink(ctx, "abc", setURL("https://example.com"))
		require.NoError(mt, err)
		assert.False(mt, f.redis.Exists(key))
	})

	rejected := []struct {
		name      string
		responses []bson.D
		mutate    func(*models.ShortLink) error
		message   string
	}{
		{"missing", []bson.D{found()}, setURL(""), "link not found"},
		{"mutation error", []bson.D{current}, func(*models.ShortLink) error { return errors.New("no change") }, "no change"},
		{"invalid url", []bson.D{current}, setURL("nope"), "invalid URL format"},
		{"blocked domain", []bson.D{current}, setURL("https://bad.example"), "domain not allowed"},
		{"expiry too far away", []bson.D{current}, func(link *models.ShortLink) error {
			expiry := time.Now().Add(9000 * time.Hour)
			link.ExpiresAt = &expiry
			return nil
		}, "exceeds maximum allowed TTL"},
		{"update failure", []bson.D{current, failure()}, setURL("https://new.example"), "failed to update link"},
	}
	for _, tt := range rejected {
		run(mt, tt.name, tt.responses, func(mt *mtest.T, f *fixture) {
			_, err := f.service.UpdateLink(ctx, "abc", tt.mutate)
			assert.ErrorContains(mt, err, tt.message)
		})
	}
}

func TestIncrementClickCount(t *testing.T) {
	mt := newMock(t)
	ctx := context.Background()
	doc := linkDoc("abc", "https://example.com", time.Now().Add(time.Hour))

	run(mt, "stats enabled", []bson.D{found(doc), modified(doc)}, func(mt *mtest.T, f *fixture) {
		_, err := f.service.IncrementClickCount(ctx, "abc")
		require.NoError(mt, err)

		assert.Equal(mt, "find", mt.GetStartedEvent().CommandName)
		clicks := mt.GetStartedEvent().Command.Lookup("update", "$set", "click_count")
		assert.EqualValues(mt, 1, clicks.AsInt64())
	})

	run(mt, "stats disabled", []bson.D{found(doc)}, func(mt *mtest.T, f *fixture) {
		f.config.App.EnableStats = false
		_, err := f.service.IncrementClickCount(ctx, "abc")
		require.NoError(mt, err)

		assert.Equal(mt, "find", mt.GetStartedEvent().CommandName)
		assert.Nil(mt, mt.GetStartedEvent(), "the click count must not be written")
	})
}

func TestDeleteLink(t *testing.T) {
	mt := newMock(t)
	ctx := context.Background()

	run(mt, "success", []bson.D{matched(1)}, func(mt *mtest.T, f *fixture) {
		key := cache.LinkCacheKey("abc")
		require.NoError(mt, f.redis.Set(key, "{}"))
		require.NoError(mt, f.service.DeleteLink(ctx, "abc"))
		assert.False(mt, f.redis.Exists(key))
	})
	run(mt, "missing", []bson.D{matched(0)}, func(mt *mtest.T, f *fixture) {
		assert.EqualError(mt, f.service.DeleteLink(ctx, "abc"), "link not found")
	})
}

func TestListLinks(t *testing.T) {
	mt := newMock(t)
	ctx := context.Background()
	links := found(linkDoc("abc", "https://example.com", time.Now().Add(time.Hour)))

	run(mt, "success", []bson.D{links, count(12)}, func(mt *mtest.T, f *fixture) {
		page, total, err := f.service.ListLinks(ctx, nil, 1, 0)
		require.NoError(mt, err)
		assert.Len(mt, page, 1)
		assert.EqualValues(mt, 12, total)
	})
	run(mt, "list failure", []bson.D{failure()}, func(mt *mtest.T, f *fixture) {
		_, _, err := f.service.ListLinks(ctx, nil, 1, 0)
		assert.Error(mt, err)
	})
	run(mt, "count failure", []bson.D{links, failure()}, func(mt *mtest.T, f *fixture) {
		_, _, err := f.service.ListLinks(ctx, nil, 1, 0)
		assert.Error(mt, err)
	})
}

func TestCleanup(t *testing.T) {
	mt := newMock(t)
	expired := found(linkDoc("old", "https://example.com", time.Now().Add(-time.Hour)))

	run(mt, "removes expired links", []bson.D{expired, matched(1)}, func(mt *mtest.T, f *fixture) {
		key := cache.LinkCacheKey("old")
		require.NoError(mt, f.redis.Set(key, "{}"))

		removed, err := NewCleanupService(f.service).ForceCleanup(context.Background())
		require.NoError(mt, err)
		assert.Equal(mt, 1, removed)
		assert.False(mt, f.redis.Exists(key))
	})
	run(mt, "nothing expired", []bson.D{found()}, func(mt *mtest.T, f *fixture) {
		removed, err := NewCleanupService(f.service).ForceCleanup(context.Background())
		require.NoError(mt, err)
		assert.Zero(mt, removed)
	})
	run(mt, "failure", []bson.D{failure()}, func(mt *mtest.T, f *fixture) {
		_, err := NewCleanupService(f.service).ForceCleanup(context.Background())
		assert.Error(mt, err)
	})
	run(mt, "start runs a first cleanup", []bson.D{expired, matched(1)}, func(mt *mtest.T, f *fixture) {
		key := cache.LinkCacheKey("old")
		require.NoError(mt, f.redis.Set(key, "{}"))

		cleanup := NewCleanupService(f.service)
		cleanup.Start()
		defer cleanup.Stop()
		assert.Eventually(mt, func() bool { return !f.redis.Exists(key) }, 5*time.Second, 10*time.Millisecond)
	})
}
