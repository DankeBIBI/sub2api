//go:build unit

package handler

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// newSubmitFormCtx 构造一个 multipart/form-data 的提交请求上下文。
func newSubmitFormCtx(t *testing.T, fields map[string]string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range fields {
		require.NoError(t, writer.WriteField(key, value))
	}
	require.NoError(t, writer.Close())

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", &buf)
	c.Request.Header.Set("Content-Type", writer.FormDataContentType())

	return c
}

// newSubmitJSONCtx 构造一个 application/json 的提交请求上下文。
func newSubmitJSONCtx(body string) *gin.Context {
	gin.SetMode(gin.TestMode)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	return c
}

func TestReadVideoSubmitParamsFromForm(t *testing.T) {
	// 回归：infinite-canvas 等画布前端用 FormData 提交。
	// 之前只按 JSON 解析，表单提交会全部落到「model is required」。
	c := newSubmitFormCtx(t, map[string]string{
		"model":   "dola-seedance-2.0",
		"prompt":  "a red panda",
		"seconds": "5",
		"size":    "1280x720",
	})

	h := &DolaVideoHandler{}
	got, err := h.readVideoSubmitParams(c)

	require.Nil(t, err)
	require.Equal(t, "dola-seedance-2.0", got.Model)
	require.Equal(t, "a red panda", got.Prompt)
	require.Equal(t, 5, got.DurationSeconds)
	require.Equal(t, "1280x720", got.Size)
}

func TestReadVideoSubmitParamsFromFormIgnoresExtraFields(t *testing.T) {
	// 画布会带一堆 dola 不认的字段（generate_audio / watermark / mode …），
	// 不能因为多了字段就报错。
	c := newSubmitFormCtx(t, map[string]string{
		"model":          "dola-seedance-2.5",
		"prompt":         "x",
		"seconds":        "10",
		"size":           "1280x720",
		"generate_audio": "true",
		"watermark":      "false",
		"mode":           "text",
	})

	h := &DolaVideoHandler{}
	got, err := h.readVideoSubmitParams(c)

	require.Nil(t, err)
	require.Equal(t, "dola-seedance-2.5", got.Model)
	require.Equal(t, 10, got.DurationSeconds)
}

func TestReadVideoSubmitParamsFromFormAcceptsDurationAlias(t *testing.T) {
	// OpenAI 协议里 duration 与 seconds 是同义字段，两个都要认。
	c := newSubmitFormCtx(t, map[string]string{
		"model":    "dola-seedance-2.0",
		"prompt":   "x",
		"duration": "15",
	})

	h := &DolaVideoHandler{}
	got, err := h.readVideoSubmitParams(c)

	require.Nil(t, err)
	require.Equal(t, 15, got.DurationSeconds)
}

func TestReadVideoSubmitParamsFromFormBadDurationFallsBackToZero(t *testing.T) {
	// 时长解析不出来按「未提供」处理：Submit 侧会按模型默认值归一，
	// 报「duration 非法」反而会拦住本来能出片的请求。
	c := newSubmitFormCtx(t, map[string]string{
		"model":   "dola-seedance-2.0",
		"prompt":  "x",
		"seconds": "abc",
	})

	h := &DolaVideoHandler{}
	got, err := h.readVideoSubmitParams(c)

	require.Nil(t, err)
	require.Equal(t, 0, got.DurationSeconds)
}

func TestReadVideoSubmitParamsFromJSON(t *testing.T) {
	c := newSubmitJSONCtx(`{"model":"dola-seedance-2.0","prompt":"a cat","seconds":5,"size":"1280x720"}`)

	h := &DolaVideoHandler{}
	got, err := h.readVideoSubmitParams(c)

	require.Nil(t, err)
	require.Equal(t, "dola-seedance-2.0", got.Model)
	require.Equal(t, "a cat", got.Prompt)
	require.Equal(t, 5, got.DurationSeconds)
	require.Equal(t, "1280x720", got.Size)
}

func TestReadVideoSubmitParamsFromJSONStringSeconds(t *testing.T) {
	// 时长以字符串出现时也要能解析（表单化 / 部分 SDK 的行为）。
	c := newSubmitJSONCtx(`{"model":"dola-seedance-2.0","prompt":"x","seconds":"30"}`)

	h := &DolaVideoHandler{}
	got, err := h.readVideoSubmitParams(c)

	require.Nil(t, err)
	require.Equal(t, 30, got.DurationSeconds)
}

func TestReadVideoSubmitParamsEmptyBody(t *testing.T) {
	c := newSubmitJSONCtx(``)

	h := &DolaVideoHandler{}
	_, err := h.readVideoSubmitParams(c)

	require.NotNil(t, err)
	require.Equal(t, http.StatusBadRequest, err.status)
}
