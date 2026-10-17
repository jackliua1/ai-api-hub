package contract

// Page is the site-wide pagination envelope of design section 5.0:
// data = {items, total, page, page_size}. Items is never nil, so an empty
// list serializes as `[]` and not as `null`.
type Page[T any] struct {
	Items    []T `json:"items"`
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}
