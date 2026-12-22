package apiconnection

import "errors"

// reasonError 在原有错误分类上补充具体原因，供页面与执行记录说明是哪一项不符合配置。
// 原因只写登记的路径、参数名和记录序号，不含请求地址、凭据或业务取值；errors.Is 仍按 kind 匹配。
type reasonError struct {
	kind   error
	reason string
}

func (e *reasonError) Error() string { return e.kind.Error() + ": " + e.reason }
func (e *reasonError) Unwrap() error { return e.kind }

// invalidResponse 说明响应内容不符合登记的原因。
func invalidResponse(reason string) error { return &reasonError{ErrResponseInvalid, reason} }

// invalidPaging 说明分页不符合约定的原因。
func invalidPaging(reason string) error { return &reasonError{ErrInvalidPagination, reason} }

// FailureReason 返回错误中的具体原因，没有时返回空字符串。
func FailureReason(err error) string {
	var detail *reasonError
	if errors.As(err, &detail) {
		return detail.reason
	}
	return ""
}

// valueKind 描述响应中某个位置的实际内容类型，帮助判断记录路径错在哪里。
func valueKind(raw []byte) string {
	if len(raw) == 0 {
		return "不存在"
	}
	switch raw[0] {
	case '{':
		return "是单个对象"
	case '[':
		return "是数组"
	case '"':
		return "是文本"
	case 'n':
		return "为空值（null）"
	case 't', 'f':
		return "是布尔值"
	}
	return "是数值"
}
