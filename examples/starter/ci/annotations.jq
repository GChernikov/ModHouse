# The JSON document of modhouse (--report json=PATH) → GitHub workflow commands (annotations).
# $dir: modules_dir from the root of the repository (the file of a message is relative to it).
def esc: gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A");
def prop: esc | gsub(":"; "%3A") | gsub(","; "%2C");
.messages[] | select(.level != "info")
| "::\(.level) " + ([if .file then "file=\($dir + .file | prop)" else empty end,
                     if .line then "line=\(.line)" else empty end,
                     "title=\(.code | prop)"] | join(",")) + "::" + (.message | esc)
