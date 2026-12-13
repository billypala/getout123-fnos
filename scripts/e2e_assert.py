#!/usr/bin/env python3
"""端到端验收用的 JSON 断言工具。

从 stdin 读 JSON，按子命令断言。断言失败时打印原因并以退出码 1 结束，
成功则退出码 0、输出 OK。

子命令：
    keys <path> <csv>        断言某节点的 key 集合**完全等于** csv 里的这些（顺序不限）
    has  <path> <key>        断言某节点包含这个 key
    eq   <path> <value>      断言某节点的值等于 value（字符串按字面比，其它按 JSON 比）
    num  <path>              断言某节点是数字
    int  <path>              断言某节点是整数
    bool <path> <true|false> 断言某节点是布尔且取值一致
    ge   <path> <min>        断言某节点是数字且 >= min
    cjk  <path>              断言某节点是含中文的字符串
    errcode <code>           断言 error.code == code，且 error 下有 message 与 hint
    errshape                 断言错误体结构统一：{"error":{"code","message","hint"}}
"""

import json
import re
import sys

CJK = re.compile(r"[\u4e00-\u9fff]")


def dig(obj, path):
    cur = obj
    if path in ("", "."):
        return cur
    for part in path.split("."):
        if isinstance(cur, list):
            try:
                cur = cur[int(part)]
                continue
            except (ValueError, IndexError):
                return None
        if not isinstance(cur, dict) or part not in cur:
            return None
        cur = cur[part]
    return cur


def fail(msg):
    print("断言失败：" + msg)
    sys.exit(1)


def main():
    if len(sys.argv) < 2:
        fail("缺少子命令")
    cmd = sys.argv[1]
    raw = sys.stdin.read()
    try:
        doc = json.loads(raw)
    except Exception as e:
        fail("响应不是合法 JSON（%s）：%s" % (e, raw[:200]))

    if cmd == "keys":
        path, expect = sys.argv[2], sys.argv[3]
        node = dig(doc, path)
        if not isinstance(node, dict):
            fail("%s 不是对象，实际 %r" % (path or "(根)", node))
        want = set(x for x in expect.split(",") if x)
        got = set(node.keys())
        if got != want:
            fail("key 集合不符\n  期望: %s\n  实际: %s\n  多出: %s\n  缺少: %s"
                 % (sorted(want), sorted(got), sorted(got - want), sorted(want - got)))
        print("OK")
        return

    if cmd == "has":
        path, key = sys.argv[2], sys.argv[3]
        node = dig(doc, path)
        if not isinstance(node, dict) or key not in node:
            fail("%s 里没有 %s，实际 %r" % (path or "(根)", key, node))
        print("OK")
        return

    if cmd == "eq":
        path, want = sys.argv[2], sys.argv[3]
        node = dig(doc, path)
        if isinstance(node, (dict, list)):
            if json.dumps(node, ensure_ascii=False, sort_keys=True) != want:
                fail("%s 的值不等于 %s，实际 %r" % (path, want, node))
        else:
            if str(node) != want:
                fail("%s 的值不等于 %s，实际 %r" % (path, want, node))
        print("OK")
        return

    if cmd == "num":
        path = sys.argv[2]
        node = dig(doc, path)
        if isinstance(node, bool) or not isinstance(node, (int, float)):
            fail("%s 不是数字，实际 %r" % (path, node))
        print("OK")
        return

    if cmd == "int":
        path = sys.argv[2]
        node = dig(doc, path)
        if isinstance(node, bool) or not isinstance(node, int):
            fail("%s 不是整数，实际 %r" % (path, node))
        print("OK")
        return

    if cmd == "bool":
        path, want = sys.argv[2], sys.argv[3].lower() == "true"
        node = dig(doc, path)
        if not isinstance(node, bool) or node != want:
            fail("%s 不是布尔 %s，实际 %r" % (path, want, node))
        print("OK")
        return

    if cmd == "ge":
        path, minv = sys.argv[2], float(sys.argv[3])
        node = dig(doc, path)
        if isinstance(node, bool) or not isinstance(node, (int, float)):
            fail("%s 不是数字，实际 %r" % (path, node))
        if node < minv:
            fail("%s = %r，小于期望的 %r" % (path, node, minv))
        print("OK")
        return

    if cmd == "cjk":
        path = sys.argv[2]
        node = dig(doc, path)
        if not isinstance(node, str) or not CJK.search(node):
            fail("%s 不是含中文的字符串，实际 %r" % (path, node))
        print("OK")
        return

    if cmd == "errcode":
        want = sys.argv[2]
        err = dig(doc, "error")
        if not isinstance(err, dict):
            fail("没有 error 对象，实际 %r" % (doc,))
        if err.get("code") != want:
            fail("error.code 应为 %s，实际 %r" % (want, err.get("code")))
        for k in ("message", "hint"):
            if k not in err:
                fail("error 里缺少 %s：%r" % (k, err))
        print("OK")
        return

    if cmd == "errshape":
        err = dig(doc, "error")
        if not isinstance(err, dict):
            fail("没有 error 对象，实际 %r" % (doc,))
        if set(err.keys()) != {"code", "message", "hint"}:
            fail("error 的 key 应为 code/message/hint，实际 %r" % (sorted(err.keys()),))
        for k, v in err.items():
            if not isinstance(v, str):
                fail("error.%s 应为字符串，实际 %r" % (k, v))
        print("OK")
        return

    if cmd == "driveok":
        # 盘符不能被冒号分隔符切成 "C" 和 "\..."。
        # 只看"路径型"字段（path / roots[].path / dirs[].path），
        # 否则会误伤真的存在的单字母目录名（比如 C:\c）。
        paths = []

        def collect(node):
            if isinstance(node, dict):
                for k, v in node.items():
                    if k == "path" and isinstance(v, str):
                        paths.append(v)
                    else:
                        collect(v)
            elif isinstance(node, list):
                for v in node:
                    collect(v)

        collect(doc)
        if not paths:
            fail("响应里没有任何 path 字段，实际 %r" % (doc,))
        good = [p for p in paths if re.match(r"^[A-Za-z]:[\\/]", p)]
        broken = [p for p in paths if re.match(r"^[A-Za-z]$", p)]
        if not good:
            fail("没找到完整的盘符路径（形如 C:\\），实际：%r" % (paths[:10],))
        if broken:
            fail("盘符被切碎了，出现了单独的盘符字母：%r" % (broken,))
        print("OK")
        return

    fail("未知子命令：" + cmd)


if __name__ == "__main__":
    main()
