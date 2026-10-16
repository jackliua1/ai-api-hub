package gateway

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// AuthCacheInvalidator implements service/apikey.CacheInvalidator against
// the same Redis the authenticator reads: issue/update/revoke DEL the cached
// identity so a revocation takes effect on the next request, not after the
// 60s TTL (design 3.1 point 2).
type AuthCacheInvalidator struct {
	rdb *redis.Client
}

// NewAuthCacheInvalidator builds the invalidator over the shared client.
func NewAuthCacheInvalidator(rdb *redis.Client) *AuthCacheInvalidator {
	return &AuthCacheInvalidator{rdb: rdb}
}

// InvalidateAuthCache drops key:{sha256(hash)}; idempotent by nature.
func (a *AuthCacheInvalidator) InvalidateAuthCache(ctx context.Context, keyHash string) error {
	if a.rdb == nil {
		return fmt.Errorf("gateway: auth cache invalidator needs a redis client")
	}
	if keyHash == "" {
		return nil
	}
	if err := a.rdb.Del(ctx, keyCacheKey(keyHash)).Err(); err != nil {
		return fmt.Errorf("gateway: invalidate key cache: %w", err)
	}
	return nil
}
