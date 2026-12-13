package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
)

// selectionFingerprint 把一次选择算成稳定指纹。
//
// 参与计算的是「选中项的 fileId 集合 + 是否展开文件夹」：
//   - fileId 排序后拼接，保证同一批选择不论提交顺序都得到同一个指纹；
//   - includeFolders 也要算进去：estimate 时不展开文件夹，扫出来的列表里
//     就没有文件夹内容，而建任务必须展开，两者的结果不能混用。
//
// 指纹只用于"这次扫描的结果能不能给建任务复用"，不是安全边界。
func selectionFingerprint(ids []int64, includeFolders bool) string {
	sorted := append([]int64(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	h := sha256.New()
	for _, id := range sorted {
		fmt.Fprintf(h, "%d,", id)
	}
	if includeFolders {
		h.Write([]byte("|folders=1"))
	} else {
		h.Write([]byte("|folders=0"))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
