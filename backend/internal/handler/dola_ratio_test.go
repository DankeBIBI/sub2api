//go:build unit

package handler

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// dolaRatioFromSize 必须与 image2api 的 videoSizeToInternal + guessRatioWH 同行为：
// 吸附到最接近的标准比例，而不是校验白名单。
// 见 image2api/backend/internal/http/handler/v1.go:299 与 docs/dola/06 §6。

func TestDolaRatioFromSizeStandardSizes(t *testing.T) {
	require.Equal(t, "16:9", dolaRatioFromSize("1280x720"))
	require.Equal(t, "9:16", dolaRatioFromSize("720x1280"))
	require.Equal(t, "1:1", dolaRatioFromSize("1024x1024"))
	require.Equal(t, "4:3", dolaRatioFromSize("1024x768"))
	require.Equal(t, "3:4", dolaRatioFromSize("768x1024"))
	// 大写与空格容错。
	require.Equal(t, "16:9", dolaRatioFromSize(" 1920X1080 "))
}

func TestDolaRatioFromSizeSnapsToNearest(t *testing.T) {
	// 非标准比例必须吸附到最近的标准比例，而不是报错或原样透传。
	// 1200x1000 = 1.2，介于 1:1(1.0) 与 4:3(1.333) 之间，靠近 4:3。
	require.Equal(t, "4:3", dolaRatioFromSize("1200x1000"))
	// 2560x1080 = 2.37，最接近 16:9(1.778)。
	require.Equal(t, "16:9", dolaRatioFromSize("2560x1080"))
}

func TestDolaRatioFromSizeUnparsableFallsBack(t *testing.T) {
	// 解析不出来返回空串，由 normalizeDolaRatio 回落 16:9。
	require.Equal(t, "", dolaRatioFromSize(""))
	require.Equal(t, "", dolaRatioFromSize("   "))
	require.Equal(t, "", dolaRatioFromSize("landscape"))
	require.Equal(t, "", dolaRatioFromSize("0x0"))
	require.Equal(t, "", dolaRatioFromSize("-1280x720"))
}
