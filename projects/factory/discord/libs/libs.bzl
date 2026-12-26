"""The files served at https://artifact.jomcgi.dev/_lib/, by published name.

The connector image puts each in /usr/share/bosun-libs/<name>; the
bosun-libs Job uploads them to the bosun-libs bucket. A library's name
carries its version: pages published earlier keep loading the version they
name, so add a new name for a new version instead of replacing a file.
sri_test.py holds the hash of each script, style and font, and the Job
refuses a stored one whose content differs.

house-3.css and house-3.js are byte copies of kit.css and kit.js: the build of
projects/shared/design-system/kit at the commit that added them. A test of the
copy proved it there, and the hashes in sri_test.py hold the two files now. A byte
copy can hold no note, so the note is here: never edit the two files. A change of
the kit goes into house-4 (the README of the kit, "Freeze").
"""

LIBS = {
    "mermaid-12.3.0.min.js": "@discord_lib_mermaid//:dist/mermaid.min.js",
    "vega-6.4.0.min.js": "@discord_lib_vega//:build/vega.min.js",
    "vega-lite-6.5.0.min.js": "@discord_lib_vega_lite//:build/vega-lite.min.js",
    "vega-embed-7.3.0.min.js": "@discord_lib_vega_embed//:build/vega-embed.min.js",
    "lucide-1.72.0.min.js": "@discord_lib_lucide//:dist/umd/lucide.min.js",
    "inter-5.3.0-latin-wght-normal.woff2": "@discord_lib_inter//:files/inter-latin-wght-normal.woff2",
    "schibsted-grotesk-5.3.0-latin-wght-normal.woff2": "@discord_lib_schibsted_grotesk//:files/schibsted-grotesk-latin-wght-normal.woff2",
    "source-sans-3-5.3.2-latin-wght-normal.woff2": "@discord_lib_source_sans_3//:files/source-sans-3-latin-wght-normal.woff2",
    "source-serif-4-5.3.2-latin-opsz-normal.woff2": "@discord_lib_source_serif_4//:files/source-serif-4-latin-opsz-normal.woff2",
    "source-serif-4-5.3.2-latin-400-italic.woff2": "@discord_lib_source_serif_4_italic//:files/source-serif-4-latin-400-italic.woff2",
    "jetbrains-mono-5.3.1-latin-wght-normal.woff2": "@discord_lib_jetbrains_mono//:files/jetbrains-mono-latin-wght-normal.woff2",
    "house-1.css": "//projects/factory/discord/libs:house/house-1.css",
    "house-1.js": "//projects/factory/discord/libs:house/house-1.js",
    "house-2.css": "//projects/factory/discord/libs:house/house-2.css",
    "house-2.js": "//projects/factory/discord/libs:house/house-2.js",
    "house-3.css": "//projects/factory/discord/libs:house/house-3.css",
    "house-3.js": "//projects/factory/discord/libs:house/house-3.js",
    "selftest/architecture.html": "//projects/factory/discord/libs:selftest/architecture.html",
    "licenses/lucide.txt": "@discord_lib_lucide//:LICENSE",
    "licenses/inter.txt": "@discord_lib_inter//:LICENSE",
    "licenses/schibsted-grotesk.txt": "@discord_lib_schibsted_grotesk//:LICENSE",
    "licenses/source-sans-3.txt": "@discord_lib_source_sans_3//:LICENSE",
    "licenses/source-serif-4.txt": "@discord_lib_source_serif_4//:LICENSE",
    "licenses/jetbrains-mono.txt": "@discord_lib_jetbrains_mono//:LICENSE",
}
