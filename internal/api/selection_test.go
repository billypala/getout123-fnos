package api

import (
	"encoding/json"
	"testing"
)

// 契约 v2：estimate / tasks 的请求体是 files 数组（必带）+ 可选的字符串 parentId。
// 这条解析一旦崩，前端全部选不中东西，所以用全等断言锁住。
func TestSelectionReqContractV2(t *testing.T) {
	raw := `{
	  "files": [
	    {"fileId": 123, "name": "毕业典礼.mp4", "size": 2254857830, "type": 0, "etag": "md5", "s3keyFlag": "231-0"},
	    {"fileId": 456, "name": "照片", "size": 0, "type": 1, "etag": "", "s3keyFlag": "231-0"}
	  ],
	  "parentId": "0",
	  "destPath": "D:\\123取回",
	  "preserveStructure": true
	}`
	var req selectionReq
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("契约 v2 的请求体必须能解析：%v", err)
	}
	if len(req.Files) != 2 {
		t.Fatalf("files 应该解析出 2 条，实际 %d", len(req.Files))
	}
	// 契约写 s3keyFlag，/api/files 返回的是 s3KeyFlag，两种都要能读进来。
	if req.Files[0].S3KeyFlag != "231-0" {
		t.Fatalf("s3keyFlag 没读进来：%q", req.Files[0].S3KeyFlag)
	}
	if req.Files[0].Size != 2254857830 || req.Files[1].Type != 1 {
		t.Fatalf("条目字段不对：%+v", req.Files)
	}
	if got := req.ParentID.or(0); got != 0 {
		t.Fatalf("parentId 是字符串 \"0\"，应该解析成 0，实际 %d", got)
	}
	ids := req.wantedIDs()
	if len(ids) != 2 || ids[0] != 123 || ids[1] != 456 {
		t.Fatalf("wantedIDs 应该按 files 顺序给出 [123 456]，实际 %v", ids)
	}
	if req.DestPath != `D:\123取回` {
		t.Fatalf("destPath 不对：%q", req.DestPath)
	}
	if req.PreserveStructure == nil || !*req.PreserveStructure {
		t.Fatal("preserveStructure 应该解析成 true")
	}
}

// 旧形态（只给 fileIds + 数字 parentId）仍要能用，便于灰度。
func TestSelectionReqLegacy(t *testing.T) {
	raw := `{"fileIds": [7, 7, 8], "parentId": 9}`
	var req selectionReq
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("旧请求体不该报错：%v", err)
	}
	if got := req.ParentID.or(0); got != 9 {
		t.Fatalf("数字 parentId 应该解析成 9，实际 %d", got)
	}
	ids := req.wantedIDs()
	if len(ids) != 2 || ids[0] != 7 || ids[1] != 8 {
		t.Fatalf("重复 id 应该去重，实际 %v", ids)
	}
}

// parentId 缺失或乱写时按 0 处理，不能把整批请求打回。
func TestSelectionReqParentIDTolerant(t *testing.T) {
	for _, raw := range []string{`{"files":[]}`, `{"parentId": null}`, `{"parentId": "abc"}`, `{"parentId": {}}`} {
		var req selectionReq
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			t.Fatalf("%s 不该解析失败：%v", raw, err)
		}
		if got := req.ParentID.or(0); got != 0 {
			t.Fatalf("%s 的 parentId 应该退化成 0，实际 %d", raw, got)
		}
	}
}
