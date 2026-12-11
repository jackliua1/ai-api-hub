// sort.go: the admin list sort parameters (design 5.3): ?sort= must hit the
// endpoint's whitelist key and ?order= is asc|desc (default desc). The result
// is a literal SQL fragment assembled only from the whitelist — never raw
// query text — which the handler passes down for the repository to splice
// into ORDER BY behind the id tiebreaker.
package admin

import (
	"errors"
	"strings"

	"github.com/gin-gonic/gin"

	"ai-api-hub/internal/apperr"
)

// sortClause resolves ?sort=&order= against the endpoint whitelist: an empty
// sort returns defaultExpr (the admin lists pass "" so an unsorted request
// keeps the repository's default id ordering), a whitelisted sort returns its
// expression with the requested direction, and any other value is 40001.
func sortClause(c *gin.Context, allowed map[string]string, defaultExpr string) (string, error) {
	order := c.DefaultQuery("order", "desc")
	if order != "asc" && order != "desc" {
		return "", apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：order").WithCause(errors.New("order must be asc or desc"))
	}
	key := c.Query("sort")
	if key == "" {
		return defaultExpr, nil
	}
	expr, ok := allowed[key]
	if !ok {
		return "", apperr.New(apperr.CodeMissingParam).
			WithMessage("参数非法：sort").WithCause(errors.New("sort key not whitelisted"))
	}
	return expr + " " + strings.ToUpper(order), nil
}
