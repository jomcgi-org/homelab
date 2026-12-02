# Helm starts each rendered document with a separator and a source comment.
/^---$/ { next }
/^# Source: / {
    include_document = ($0 !~ /^# Source: external-secrets\/templates\/crds\//)
    if (include_document) print "---"
}
include_document { print }
