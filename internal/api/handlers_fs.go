package api

import (
	"context"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/billypala/getout123-fnos/internal/trimapi"
)

// authorizedItem 是用户授权给本应用的一个目录。
type authorizedItem struct {
	Path         string `json:"path"`
	SemanticPath string `json:"semanticPath"`
	Readable     bool   `json:"readable"`
	Writable     bool   `json:"writable"`
	Deletable    bool   `json:"deletable"`
	Kind         string `json:"kind"`
}

// authorizedResp 是 GET /api/fs/authorized 的返回体。
type authorizedResp struct {
	Authorized []authorizedItem `json:"authorized"`
	Shared     []string         `json:"shared"`
	Available  bool             `json:"available"`
}

// handleFSAuthorized 查询"用户授权给本应用的目录"。
//
// 飞牛的正解是授权模型：用户在飞牛原生选择器里选目录，系统把该目录授权给应用，
// 应用才能读写。自己扫 /vol* 是看不到别人的用户目录的（应用以独立用户运行）。
//
// 身份只认网关注入的 Header（X-Trim-Userid 等），**绝不信任前端传来的 uid**。
func (s *Server) handleFSAuthorized(w http.ResponseWriter, r *http.Request) {
	out := authorizedResp{Authorized: []authorizedItem{}, Shared: []string{}, Available: false}

	// 应用自己的共享目录：永远可写，不依赖授权。
	out.Shared = trimapi.SplitPaths(os.Getenv(trimapi.EnvSharePaths))
	if out.Shared == nil {
		out.Shared = []string{} // 契约里是数组，不能是 null
	}

	if s.trim == nil {
		s.opt.Logf("授权目录查询：未初始化开放 API 客户端")
		writeJSON(w, out)
		return
	}
	if ok, reason := s.trim.Available(); !ok {
		// 非 fpk / socket 不存在 / 令牌缺失：降级，不报 500。
		s.opt.Logf("授权目录查询不可用：%s", reason)
		writeJSON(w, out)
		return
	}

	uid := trimUIDFromRequest(r)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	paths, err := s.trim.GetUserAccessibleFolders(ctx, uid)
	if err != nil {
		s.opt.Logf("查询授权目录失败：%v", err)
		writeJSON(w, out)
		return
	}

	// 只保留真实存在、且合法位于 /vol<N> 下的路径。
	valid := make([]string, 0, len(paths))
	for _, p := range paths {
		clean, err := trimapi.ValidateVolumePath(p)
		if err != nil {
			s.opt.Logf("授权目录 %q 不合法，已忽略：%v", p, err)
			continue
		}
		if !trimapi.ExistsAndAccessible(clean) {
			s.opt.Logf("授权目录 %q 不存在或不是目录，已忽略", clean)
			continue
		}
		valid = append(valid, clean)
	}
	if len(valid) == 0 {
		out.Available = true
		writeJSON(w, out)
		return
	}

	// 查当前用户对它们的读写权限。
	aclByPath := map[string]trimapi.ACL{}
	if acl, err := s.trim.CheckUserACL(ctx, uid, valid); err != nil {
		s.opt.Logf("查询目录权限失败：%v", err)
	} else {
		for _, a := range acl {
			aclByPath[a.Path] = a
		}
	}

	// 语义化路径：把 /vol2/1000 翻译成「存储空间2/我的文件」，页面上要显示这个。
	semByPath := map[string]string{}
	if sem, err := s.trim.ConvertPath(ctx, valid); err != nil {
		s.opt.Logf("转换语义路径失败：%v", err)
	} else {
		for _, sp := range sem {
			semByPath[sp.Path] = sp.SemanticPath
		}
	}

	for _, p := range valid {
		a := aclByPath[p]
		// 契约要求：只保留 readable:true 的条目。
		// 路径不存在或应用无权读取时，checkUserACL 三项都会是 false。
		if !a.Readable {
			continue
		}
		item := authorizedItem{
			Path:         p,
			SemanticPath: semByPath[p],
			Readable:     a.Readable,
			Writable:     a.Writable,
			Deletable:    a.Deletable,
			Kind:         "granted",
		}
		if item.SemanticPath == "" {
			// 语义化失败时退回底层路径，至少不让前端拿到空串。
			item.SemanticPath = p
		}
		out.Authorized = append(out.Authorized, item)
	}
	sort.Slice(out.Authorized, func(i, j int) bool {
		return out.Authorized[i].SemanticPath < out.Authorized[j].SemanticPath
	})
	out.Available = true
	writeJSON(w, out)
}

// trimUIDFromRequest 取网关注入的用户 id。
// 只认 X-Trim-Userid；取不到就用 1000（飞牛默认的第一个用户）。
// 前端 query/body 里的 uid 一律不看。
func trimUIDFromRequest(r *http.Request) int64 {
	v := strings.TrimSpace(r.Header.Get("X-Trim-Userid"))
	if v == "" {
		return 1000
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 1000
	}
	return n
}
