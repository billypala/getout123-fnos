package cloud

import (
	"context"
	"encoding/json"
)

// TrafficCheck 是 /b/api/file/download/traffic/check 的返回（字段名照 123 实测，不要改名）。
//
// 语义要点（这是最容易误用的地方）：
//   - **非闲时**（IsIdleFreeTime=false）时 IsBlocked 恒为 true，因为它只看"现在能不能免费下"。
//     所以 IsBlocked 只有在 IsIdleFreeTime=true 时才能用来判断"这个文件是否首传"。
//   - fids 传 [0] 是干净的余额探针：只返回 Balance / IsIdleFreeTime，size 与 needPay 都是 0。
//   - **批量不可靠**：传多个 fid 时 ClientFileSize 只等于其中一个的大小、TotalFileSize 为 0。
//     所以必须一个 fid 一次请求。
type TrafficCheck struct {
	IsBlocked             bool   `json:"isBlocked"`
	IsTrafficExceeded     bool   `json:"isTrafficExceeded"`
	ClientFileSize        int64  `json:"clientFileSize"`
	OriginalFileSize      int64  `json:"originalFileSize"`
	OriginalRemainTraffic int64  `json:"originalRemainTraffic"`
	NeedPay               int64  `json:"needPay"`
	Balance               int64  `json:"balance"`
	IsIdleFreeTime        bool   `json:"isIdleFreeTime"`
	IsNewMember           bool   `json:"isNewMember"`
	AllowPayCombination   bool   `json:"allowPayCombination"`
	CashierEnv            string `json:"cashierEnv"`
	TotalFileSize         int64  `json:"totalFileSize"`
}

// CheckTraffic 预检若干文件（**一次只传一个 fid**）。
//
// 单独用 5 req/s 的令牌桶（与 file/list 的 3 req/s 分开算），
// 保证两次预检之间至少隔 200ms，不会把 123 打爆。
// 这个接口不走签名重试：预检是只读查询，一次失败就如实报错，别把请求翻倍。
func (c *Client) CheckTraffic(ctx context.Context, fids []int64) (TrafficCheck, error) {
	var out TrafficCheck
	body, err := json.Marshal(map[string]any{"fids": fids})
	if err != nil {
		return out, err
	}
	data, err := c.call(ctx, callOpts{
		method:      "POST",
		url:         c.YunBase() + "/b/api/file/download/traffic/check",
		path:        "/b/api/file/download/traffic/check",
		body:        body,
		needTok:     true,
		bucket:      c.trafficBucket,
		noSignRetry: true,
	})
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, &Error{Kind: KindSignChanged, Msg: "预检接口格式变了：" + snippet(data)}
	}
	return out, nil
}
