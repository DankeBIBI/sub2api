//go:build unit

package admin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDolaImportCookiesFromList(t *testing.T) {
	// 多条 cookie = 多个账号：这是「一条 = 一个号」契约的入口。
	req := importDolaRequest{
		Cookies: []string{"a1", "", "  ", "a2"},
	}

	require.Equal(t, []string{"a1", "a2"}, dolaImportCookies(req))
}

func TestDolaImportCookiesFallsBackToSingleField(t *testing.T) {
	// 旧客户端只发 cookie 字段：必须仍然可用。
	req := importDolaRequest{Cookie: "single"}

	require.Equal(t, []string{"single"}, dolaImportCookies(req))
}

func TestDolaImportCookiesPrefersListOverSingleField(t *testing.T) {
	req := importDolaRequest{Cookies: []string{"a1"}, Cookie: "ignored"}

	require.Equal(t, []string{"a1"}, dolaImportCookies(req))
}

func TestDolaImportCookiesEmpty(t *testing.T) {
	require.Empty(t, dolaImportCookies(importDolaRequest{}))
	require.Empty(t, dolaImportCookies(importDolaRequest{Cookies: []string{"", "   "}}))
}

func TestDolaImportRequestOnlyNeedsCookie(t *testing.T) {
	// 形态对齐 image2api：管理员只提供 cookie，其余字段全部可缺省。
	// 这条锁住「不要再往请求体里加必填项」——每个新增字段都会
	// 逼前端多一个输入框，偏离「只要 cookie」的契约。
	req := importDolaRequest{Cookies: []string{"a1"}}

	require.Equal(t, []string{"a1"}, dolaImportCookies(req))
	require.Empty(t, req.Name)
	require.Empty(t, req.NamePrefix)
	require.Empty(t, req.Region)
	require.Empty(t, req.ProxyURL)
	require.Empty(t, req.GroupIDs)
	require.Zero(t, req.AccountID)
}

func TestDolaImportNameSingleUsesExplicitName(t *testing.T) {
	// 单条导入时管理员填的名字要原样用上。
	taken := map[string]bool{}
	name := dolaImportName(importDolaRequest{Name: "  我的号  "}, 0, 1, taken)

	require.Equal(t, "我的号", name)
}

func TestDolaImportNameBatchNumbersByPrefix(t *testing.T) {
	// 批量时按前缀 + 序号自动编号，管理员不用逐个起名。
	taken := map[string]bool{}
	req := importDolaRequest{NamePrefix: "HK-号"}

	require.Equal(t, "HK-号-1", dolaImportName(req, 0, 3, taken))
	require.Equal(t, "HK-号-2", dolaImportName(req, 1, 3, taken))
	require.Equal(t, "HK-号-3", dolaImportName(req, 2, 3, taken))
}

func TestDolaImportNameFallsBackToDefaultPrefix(t *testing.T) {
	taken := map[string]bool{}

	require.Equal(t, "Dola-1", dolaImportName(importDolaRequest{}, 0, 2, taken))
	require.Equal(t, "Dola-2", dolaImportName(importDolaRequest{}, 1, 2, taken))
}

func TestDolaImportNameTreatsBatchNameAsPrefix(t *testing.T) {
	// 批量时显式 Name 当前缀用，保证一次给全批起同一个名字模板。
	taken := map[string]bool{}
	req := importDolaRequest{Name: "日本"}

	require.Equal(t, "日本-1", dolaImportName(req, 0, 2, taken))
	require.Equal(t, "日本-2", dolaImportName(req, 1, 2, taken))
}

func TestDolaImportNameAvoidsExistingAccounts(t *testing.T) {
	// 库里已有 Dola-1 时不能撞名：否则管理员分不清新旧两个号。
	taken := map[string]bool{"Dola-1": true}
	req := importDolaRequest{}

	require.Equal(t, "Dola-2", dolaImportName(req, 0, 1, taken))
}

func TestDolaImportNameAvoidsCollisionWithinSameBatch(t *testing.T) {
	// 同一批里不能生成重名。
	taken := map[string]bool{}
	req := importDolaRequest{}

	first := dolaImportName(req, 0, 2, taken)
	second := dolaImportName(req, 1, 2, taken)

	require.Equal(t, "Dola-1", first)
	require.Equal(t, "Dola-2", second)
	require.NotEqual(t, first, second)
}

func TestDolaCookiePreviewHidesMiddle(t *testing.T) {
	// 中间的敏感字段不能出现在预览里：只露首字段名 + 尾部若干字符。
	preview := dolaCookiePreview("sessionid=abc; sid_guard=def; passport_auth_status_ss=zzzz")

	require.Contains(t, preview, "sessionid")
	require.NotContains(t, preview, "sid_guard")
	require.NotContains(t, preview, "passport_auth_status_ss")
}

func TestDolaCookiePreviewEmpty(t *testing.T) {
	require.Empty(t, dolaCookiePreview(""))
	require.Empty(t, dolaCookiePreview("   "))
}

func TestDolaCookiePreviewWithoutEquals(t *testing.T) {
	require.Equal(t, "…", dolaCookiePreview("garbage"))
}
