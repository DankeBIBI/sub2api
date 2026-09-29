package dola

import (
	"crypto/rand"
	"math/big"

	"github.com/google/uuid"
)

// randomDigits 生成 n 位随机十进制数字串(浏览器端 device_id / web_id 的形态)。
func randomDigits(n int) string {
	out := make([]byte, 0, n)
	// 首位非 0,贴近真实雪花 ID
	first, err := rand.Int(rand.Reader, big.NewInt(9))
	if err != nil {
		return "1" + repeatDigits(n-1)
	}
	out = append(out, byte('1'+first.Int64()))
	for len(out) < n {
		d, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			out = append(out, '0')
			continue
		}
		out = append(out, byte('0'+d.Int64()))
	}
	return string(out)
}

func repeatDigits(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = '0'
	}
	return string(b)
}

// randomUUID 生成请求里用的 uuid(消息 id / 序列号)。
func randomUUID() string {
	return uuid.NewString()
}

// DeviceComplete 判断设备身份是否齐全(缺任一项就该重新生成并持久化)。
func DeviceComplete(d Device) bool {
	return d.DeviceID != "" && d.WebID != "" && d.TeaUUID != "" && d.WebTabID != ""
}
