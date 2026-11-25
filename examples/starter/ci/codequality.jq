# The JSON document of modhouse (--report json=PATH) → GitLab Code Quality.
# $dir: modules_dir from the root of the repository (the file of a message is relative to it).
[.messages[] | select(.file) | {
  description: .message, check_name: .code,
  severity: ({error: "major", warning: "minor"}[.level] // "info"),
  fingerprint: ([.code, .file, .line, .message] | map(tostring) | join("|") | @base64),
  location: {path: ($dir + .file), lines: {begin: (.line // 1)}}
}]
