package dev.hsync.android.core

/**
 * 忽略规则匹配，语义与 client-pc/internal/syncer/scan.go 的 doublestar 用法一致：
 * - `**` 匹配任意层目录
 * - `*` / `?` 不跨越 `/`
 * - 不含 `/` 的模式同时匹配文件名
 */
object Glob {
    private val cache = HashMap<String, Regex>()

    fun matches(patterns: List<String>, rel: String, isDir: Boolean): Boolean {
        val cleanRel = rel.trim('/')
        for (raw in patterns) {
            val p = raw.trim().replace('\\', '/').removePrefix("./")
            if (p.isEmpty()) continue
            val re = cache.getOrPut(p) { toRegex(p) }
            if (re.containsMatchIn(cleanRel)) return true
            if (isDir && re.containsMatchIn("$cleanRel/x")) return true
            if (!p.contains('/') && re.containsMatchIn(cleanRel.substringAfterLast('/'))) return true
        }
        return false
    }

    private fun toRegex(pattern: String): Regex {
        val sb = StringBuilder("^")
        var i = 0
        while (i < pattern.length) {
            val c = pattern[i]
            when {
                c == '*' && i + 1 < pattern.length && pattern[i + 1] == '*' -> {
                    val slashAfter = i + 2 < pattern.length && pattern[i + 2] == '/'
                    if (slashAfter) {
                        sb.append("(?:.*/)?")
                        i += 3
                    } else {
                        sb.append(".*")
                        i += 2
                    }
                }
                c == '*' -> {
                    sb.append("[^/]*")
                    i++
                }
                c == '?' -> {
                    sb.append("[^/]")
                    i++
                }
                c == '[' -> {
                    val end = pattern.indexOf(']', i + 1)
                    if (end < 0) {
                        sb.append(Regex.escape("["))
                        i++
                    } else {
                        val body = pattern.substring(i + 1, end).replace("\\", "\\\\")
                        sb.append('[').append(body).append(']')
                        i = end + 1
                    }
                }
                else -> {
                    sb.append(Regex.escape(c.toString()))
                    i++
                }
            }
        }
        sb.append('$')
        return Regex(sb.toString())
    }
}
