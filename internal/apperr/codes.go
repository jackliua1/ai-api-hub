package apperr

// Business error codes and their response specification (design section 5.0).
//
// The table below is the single source of truth for the whole site: the HTTP
// status, the client-facing message and the OpenAI error type of every code
// come from here. Services must pick a code instead of inventing statuses or
// hand-written JSON, so no handler can drift from the contract.
const (
	// CodeOK is the success code of the business envelope; it is never an
	// error (apperr.New(0) collapses into the internal error).
	CodeOK = 0

	// 40000–40999: parameter / request format problems (HTTP 400).
	CodeMissingParam  = 40001 // 参数缺失
	CodeInvalidAmount = 40002 // 金额非法

	// 未登录 / token 失效或被踢出 (HTTP 401).
	CodeUnauthorized = 40100

	// 余额不足 / 欠费拦截 (HTTP 402).
	CodeInsufficientBalance = 40200

	// 无权限 / 账号 pending·disabled (HTTP 403).
	CodeForbidden          = 40300
	CodeNotAdmin           = 40301 // 非管理员
	CodeAccountNotReviewed = 40302 // 账号未审核
	CodeRegisterClosed     = 40303 // 注册关闭
	CodeInviteOnly         = 40304 // 仅邀请码注册

	// 资源不存在 (HTTP 404).
	CodeNotFound    = 40400
	CodeKeyNotFound = 40401 // Key 不存在

	// 状态冲突（幂等保护）(HTTP 409).
	CodeConflict        = 40900
	CodeOrderProcessed  = 40901 // 订单已处理
	CodeInviteExhausted = 40902 // 邀请码已用完
	CodeInviteUsed      = 40903 // 邀请码已被使用不可删除

	// 限流 (HTTP 429).
	CodeRateLimited = 42900

	// Key 当日消费限额用尽 (HTTP 429)。OpenAI 域映射为 insufficient_quota /
	// key_quota_exceeded，与普通限流 rate_limit_exceeded 区分（设计 5.0）。
	CodeKeyDailyQuota = 42901

	// 服务端错误 (HTTP 5xx)：对客只有 internal_error，细节仅进日志。
	CodeInternal           = 50000
	CodeUpstreamError      = 50200 // 上游渠道错误
	CodeNoAvailableChannel = 50300 // 无可用渠道
	CodeUpstreamTimeout    = 50400 // 上游超时
)

// MessageInternal is the only text a client ever sees for a server-side
// failure (design section 5.0: 对客只回 internal_error，细节仅进日志).
const MessageInternal = "internal_error"

// spec is the response contract of one business code: how it reaches the
// client in the business domain and its equivalent type in the OpenAI domain.
type spec struct {
	HTTPStatus int
	Message    string
	OpenAIType string
}

// table is the shared error code table of design section 5.0. CodeOK is
// deliberately absent: success is not an error and must never be emitted
// through apperr. Every entry carries the OpenAI type of the equivalent
// failure so the /v1 domain can reuse the same codes later.
var table = map[int]spec{
	// 40000–40999 → 400
	CodeMissingParam:  {HTTPStatus: 400, Message: "参数缺失", OpenAIType: "invalid_request_error"},
	CodeInvalidAmount: {HTTPStatus: 400, Message: "金额非法", OpenAIType: "invalid_request_error"},

	// 40100 → 401
	CodeUnauthorized: {HTTPStatus: 401, Message: "未登录或登录已失效", OpenAIType: "authentication_error"},

	// 40200 → 402
	CodeInsufficientBalance: {HTTPStatus: 402, Message: "余额不足", OpenAIType: "insufficient_quota"},

	// 40300 段 → 403
	CodeForbidden:          {HTTPStatus: 403, Message: "无权限", OpenAIType: "permission_error"},
	CodeNotAdmin:           {HTTPStatus: 403, Message: "需要管理员权限", OpenAIType: "permission_error"},
	CodeAccountNotReviewed: {HTTPStatus: 403, Message: "账号未通过审核", OpenAIType: "permission_error"},
	CodeRegisterClosed:     {HTTPStatus: 403, Message: "注册已关闭", OpenAIType: "permission_error"},
	CodeInviteOnly:         {HTTPStatus: 403, Message: "当前仅支持邀请码注册", OpenAIType: "permission_error"},

	// 40400 段 → 404
	CodeNotFound:    {HTTPStatus: 404, Message: "资源不存在", OpenAIType: "not_found_error"},
	CodeKeyNotFound: {HTTPStatus: 404, Message: "API Key 不存在", OpenAIType: "not_found_error"},

	// 40900 段 → 409
	CodeConflict:        {HTTPStatus: 409, Message: "状态冲突", OpenAIType: "invalid_request_error"},
	CodeOrderProcessed:  {HTTPStatus: 409, Message: "订单已处理", OpenAIType: "invalid_request_error"},
	CodeInviteExhausted: {HTTPStatus: 409, Message: "邀请码已用完", OpenAIType: "invalid_request_error"},
	CodeInviteUsed:      {HTTPStatus: 409, Message: "邀请码已被使用，不可删除", OpenAIType: "invalid_request_error"},

	// 42900 → 429
	CodeRateLimited:   {HTTPStatus: 429, Message: "请求过于频繁，请稍后再试", OpenAIType: "rate_limit_error"},
	CodeKeyDailyQuota: {HTTPStatus: 429, Message: "该 Key 当日消费限额已用尽，请明日再试或联系管理员调整", OpenAIType: "insufficient_quota"},

	// 5xx：对客只有 generic message
	CodeInternal:           {HTTPStatus: 500, Message: MessageInternal, OpenAIType: "api_error"},
	CodeUpstreamError:      {HTTPStatus: 502, Message: MessageInternal, OpenAIType: "api_error"},
	CodeNoAvailableChannel: {HTTPStatus: 503, Message: MessageInternal, OpenAIType: "api_error"},
	CodeUpstreamTimeout:    {HTTPStatus: 504, Message: MessageInternal, OpenAIType: "api_error"},
}
