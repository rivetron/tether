package repository

import (
	"context"
	"testing"

	"github.com/rivetron/tether/src/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

const namespace = "test.short_links"

func linkDoc(code string) bson.D {
	return bson.D{
		{Key: "_id", Value: primitive.NewObjectID()},
		{Key: "original_url", Value: "https://example.com"},
		{Key: "short_code", Value: code},
		{Key: "is_active", Value: true},
	}
}

func found(docs ...bson.D) bson.D {
	return mtest.CreateCursorResponse(0, namespace, mtest.FirstBatch, docs...)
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

// run executes a test against a mocked MongoDB that replies with the given responses
func run(mt *mtest.T, name string, responses []bson.D, test func(mt *mtest.T, repo *LinkRepository)) {
	mt.Helper()
	mt.Run(name, func(mt *mtest.T) {
		mt.AddMockResponses(responses...)
		test(mt, NewLinkRepository(mt.DB))
	})
}

func TestCreate(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	run(mt, "success", []bson.D{mtest.CreateSuccessResponse()}, func(mt *mtest.T, repo *LinkRepository) {
		link, err := repo.Create(context.Background(), &models.ShortLink{ShortCode: "abc", ClickCount: 5})
		require.NoError(mt, err)
		assert.False(mt, link.ID.IsZero())
		assert.True(mt, link.IsActive)
		assert.Zero(mt, link.ClickCount)
		assert.False(mt, link.CreatedAt.IsZero())
	})

	duplicate := mtest.CreateWriteErrorsResponse(mtest.WriteError{Code: 11000, Message: "duplicate key"})
	run(mt, "duplicate", []bson.D{duplicate}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.Create(context.Background(), &models.ShortLink{})
		assert.EqualError(mt, err, "short code already exists")
	})

	run(mt, "failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.Create(context.Background(), &models.ShortLink{})
		assert.ErrorContains(mt, err, "failed to create links")
	})
}

func TestGet(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	id := primitive.NewObjectID().Hex()

	run(mt, "found", []bson.D{found(linkDoc("abc"))}, func(mt *mtest.T, repo *LinkRepository) {
		link, err := repo.Get(context.Background(), id)
		require.NoError(mt, err)
		assert.Equal(mt, "abc", link.ShortCode)
	})
	run(mt, "invalid id", nil, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.Get(context.Background(), "nope")
		assert.ErrorContains(mt, err, "invalid ID format")
	})
	run(mt, "missing", []bson.D{found()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.Get(context.Background(), id)
		assert.EqualError(mt, err, "link not found")
	})
	run(mt, "failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.Get(context.Background(), id)
		assert.ErrorContains(mt, err, "failed to get link")
	})
}

func TestGetByShortCode(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	run(mt, "found", []bson.D{found(linkDoc("abc"))}, func(mt *mtest.T, repo *LinkRepository) {
		link, err := repo.GetByShortCode(context.Background(), "abc")
		require.NoError(mt, err)
		assert.Equal(mt, "https://example.com", link.OriginalURL)

		filter := mt.GetStartedEvent().Command.Lookup("filter").Document()
		assert.Equal(mt, "abc", filter.Lookup("short_code").StringValue())
		assert.True(mt, filter.Lookup("is_active").Boolean(), "deleted links must not be returned")
	})
	run(mt, "missing", []bson.D{found()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.GetByShortCode(context.Background(), "abc")
		assert.EqualError(mt, err, "link not found")
	})
	run(mt, "failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.GetByShortCode(context.Background(), "abc")
		assert.ErrorContains(mt, err, "failed to get link")
	})
}

func TestUpdate(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	updates := map[string]func(repo *LinkRepository) (*models.ShortLink, error){
		"by id": func(repo *LinkRepository) (*models.ShortLink, error) {
			return repo.Update(context.Background(), primitive.NewObjectID(), &models.ShortLink{})
		},
		"by short code": func(repo *LinkRepository) (*models.ShortLink, error) {
			return repo.UpdateByShortCode(context.Background(), "abc", &models.ShortLink{})
		},
	}

	for name, update := range updates {
		run(mt, name, []bson.D{modified(linkDoc("abc"))}, func(mt *mtest.T, repo *LinkRepository) {
			link, err := update(repo)
			require.NoError(mt, err)
			assert.Equal(mt, "abc", link.ShortCode)
		})
		run(mt, name+" missing", []bson.D{modified(nil)}, func(mt *mtest.T, repo *LinkRepository) {
			_, err := update(repo)
			assert.EqualError(mt, err, "link not found")
		})
		run(mt, name+" failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
			_, err := update(repo)
			assert.ErrorContains(mt, err, "failed to update link")
		})
	}
}

func TestDelete(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	deletes := map[string]func(repo *LinkRepository) error{
		"by id": func(repo *LinkRepository) error {
			return repo.Delete(context.Background(), primitive.NewObjectID())
		},
		"by short code": func(repo *LinkRepository) error {
			return repo.DeleteByShortCode(context.Background(), "abc")
		},
	}

	for name, remove := range deletes {
		run(mt, name, []bson.D{matched(1)}, func(mt *mtest.T, repo *LinkRepository) {
			assert.NoError(mt, remove(repo))
			assert.Equal(mt, "update", mt.GetStartedEvent().CommandName, "links are only deactivated")
		})
		run(mt, name+" missing", []bson.D{matched(0)}, func(mt *mtest.T, repo *LinkRepository) {
			assert.EqualError(mt, remove(repo), "link not found")
		})
		run(mt, name+" failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
			assert.ErrorContains(mt, remove(repo), "failed to delete link")
		})
	}
}

func TestListAndExpired(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	lists := map[string]func(repo *LinkRepository) ([]*models.ShortLink, error){
		"list": func(repo *LinkRepository) ([]*models.ShortLink, error) {
			return repo.List(context.Background(), map[string]any{"creator_ip": "10.0.0.1"}, 10, 0)
		},
		"expired": func(repo *LinkRepository) ([]*models.ShortLink, error) {
			return repo.GetExpiredLinks(context.Background(), 10)
		},
	}

	for name, list := range lists {
		run(mt, name, []bson.D{found(linkDoc("a"), linkDoc("b"))}, func(mt *mtest.T, repo *LinkRepository) {
			links, err := list(repo)
			require.NoError(mt, err)
			require.Len(mt, links, 2)
			assert.Equal(mt, "b", links[1].ShortCode)
		})
		run(mt, name+" failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
			_, err := list(repo)
			assert.ErrorContains(mt, err, "failed to find")
		})
		badDoc := bson.D{{Key: "short_code", Value: 42}}
		run(mt, name+" undecodable", []bson.D{found(badDoc)}, func(mt *mtest.T, repo *LinkRepository) {
			_, err := list(repo)
			assert.ErrorContains(mt, err, "failed to decode")
		})
	}
}

func TestCountAndExists(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))
	count := found(bson.D{{Key: "n", Value: 3}})

	run(mt, "count", []bson.D{count}, func(mt *mtest.T, repo *LinkRepository) {
		total, err := repo.Count(context.Background(), nil)
		require.NoError(mt, err)
		assert.EqualValues(mt, 3, total)
	})
	run(mt, "count failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.Count(context.Background(), nil)
		assert.ErrorContains(mt, err, "failed to count links")
	})
	run(mt, "exists", []bson.D{count}, func(mt *mtest.T, repo *LinkRepository) {
		exists, err := repo.CheckShortCodeExists(context.Background(), "abc")
		require.NoError(mt, err)
		assert.True(mt, exists)
	})
	run(mt, "does not exist", []bson.D{found()}, func(mt *mtest.T, repo *LinkRepository) {
		exists, err := repo.CheckShortCodeExists(context.Background(), "abc")
		require.NoError(mt, err)
		assert.False(mt, exists)
	})
	run(mt, "exists failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
		_, err := repo.CheckShortCodeExists(context.Background(), "abc")
		assert.ErrorContains(mt, err, "failed to check short code existence")
	})
}

func TestBulkDeactivate(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	run(mt, "success", []bson.D{matched(2)}, func(mt *mtest.T, repo *LinkRepository) {
		assert.NoError(mt, repo.BulkDeactivate(context.Background(), []string{"a", "b"}))
	})
	run(mt, "failure", []bson.D{failure()}, func(mt *mtest.T, repo *LinkRepository) {
		assert.ErrorContains(mt, repo.BulkDeactivate(context.Background(), []string{"a"}), "failed to bulk deactivate links")
	})
}
