package admin

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.laravel.com/db"

	"halogenhq.dev/halogen/action"
	"halogenhq.dev/halogen/schema"

	"app/internal/llmapi"
	"app/models"
)

// The models table renders a favorite star and a performance rating
// per row through computed columns, which run per record. Favorites
// and ratings are small aggregates, so they are cached process-wide
// for a few seconds instead of querying per row; toggling a favorite
// invalidates the cache immediately.
var starsCache struct {
	sync.Mutex
	at        time.Time
	favorites map[int64]bool
	ratings   map[int64]llmapi.Rating
}

func cachedStars(ctx context.Context) (map[int64]bool, map[int64]llmapi.Rating) {
	starsCache.Lock()
	defer starsCache.Unlock()
	if time.Since(starsCache.at) < 5*time.Second && starsCache.favorites != nil {
		return starsCache.favorites, starsCache.ratings
	}
	favorites, err := llmapi.FavoriteSet(ctx, db.From(ctx))
	if err != nil || favorites == nil {
		favorites = map[int64]bool{}
	}
	ratings, err := llmapi.Ratings(ctx, db.From(ctx))
	if err != nil || ratings == nil {
		ratings = map[int64]llmapi.Rating{}
	}
	starsCache.at = time.Now()
	starsCache.favorites = favorites
	starsCache.ratings = ratings
	return favorites, ratings
}

// cachedFavoritesOnly reads the cache without a request context
// (action ColorFunc has none); a cold cache reads as no favorites
// until the next table render warms it.
func cachedFavoritesOnly() map[int64]bool {
	starsCache.Lock()
	defer starsCache.Unlock()
	if starsCache.favorites == nil {
		return map[int64]bool{}
	}
	return starsCache.favorites
}

func invalidateStarsCache() {
	starsCache.Lock()
	starsCache.at = time.Time{}
	starsCache.favorites = nil
	starsCache.ratings = nil
	starsCache.Unlock()
}

// ToggleFavorite is the ★ record action on Models: the owner's
// manual favorite. Favorites are tried first in auto routing and
// flagged in GET /v1/models. They persist in the settings row
// gollm_favorite_models (see llmapi.FavoritesSetting), so no column
// or table is added to the original schema.
type ToggleFavorite struct{}

func (ToggleFavorite) Definition(d *action.Definition[models.CatalogModel, struct{}]) *action.Definition[models.CatalogModel, struct{}] {
	// Icon only, per the owner: no visible text on the button.
	// The label is just the star glyph (aria), the tooltip carries
	// the words, and color distinguishes favorite (warning) from
	// not (gray).
	return d.IconButton().
		Icon(schema.IconStar).
		Tooltip("Marcar o quitar favorito").
		LabelFunc(func(ctx context.Context, record *models.CatalogModel) string {
			favorites, _ := cachedStars(ctx)
			if favorites[record.ID] {
				return "★"
			}
			return "☆"
		}).
		ColorFunc(func(record *models.CatalogModel) schema.Color {
			favorites := cachedFavoritesOnly()
			if favorites[record.ID] {
				return schema.ColorWarning
			}
			return schema.ColorGray
		})
}

func (ToggleFavorite) Authorize(_ context.Context, user *models.User, _ *models.CatalogModel) error {
	if user == nil {
		return fmt.Errorf("sign in first")
	}
	return nil
}

func (ToggleFavorite) Handle(ctx context.Context, record *models.CatalogModel, _ *models.User, _ struct{}) (*action.Result, error) {
	nowFavorite, err := llmapi.ToggleFavorite(ctx, db.From(ctx), record.ID)
	if err != nil {
		return nil, err
	}
	invalidateStarsCache()
	if nowFavorite {
		return action.Success("★ " + record.DisplayName + " es favorito: auto lo probará primero"), nil
	}
	return action.Success("☆ " + record.DisplayName + " ya no es favorito"), nil
}

// The TokenHarbor :free lineup rotates; the last lineup an
// allowance read reported lives in settings (llmapi). Cached a few
// seconds like the stars, for the computed column in Modelos.
var tokenHarborLineupCache struct {
	sync.Mutex
	at     time.Time
	models map[string]bool
	known  bool
}

func cachedTokenHarborLineup(ctx context.Context) (map[string]bool, bool) {
	tokenHarborLineupCache.Lock()
	defer tokenHarborLineupCache.Unlock()
	if time.Since(tokenHarborLineupCache.at) < 5*time.Second && tokenHarborLineupCache.models != nil {
		return tokenHarborLineupCache.models, tokenHarborLineupCache.known
	}
	list, known, err := llmapi.TokenHarborCurrentFreeModels(ctx, db.From(ctx))
	if err != nil {
		list, known = nil, false
	}
	models := make(map[string]bool, len(list))
	for _, id := range list {
		models[id] = true
	}
	tokenHarborLineupCache.at = time.Now()
	tokenHarborLineupCache.models = models
	tokenHarborLineupCache.known = known
	return models, known
}
