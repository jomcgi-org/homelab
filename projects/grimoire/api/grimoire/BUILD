# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load("//projects/shared/design-system/kit:blocks.bzl", "kit_block_test")

py_library(
    name = "grimoire",
    srcs = glob(
        ["*.py"],
        exclude = [
            "*_test.py",
            "sqlite_fixture.py",
            "audience_matrix.py",
            "notes_matrix.py",
            "play_embedding_matrix.py",
            "postgres_fixture.py",
        ],
    ),
    # join_landing.py reads the landing's style and browser script at import time.
    data = [
        "join_landing.css",
        "//projects/grimoire/web/friends:join_landing_script",
    ],
    imports = [".."],
    visibility = ["//projects/grimoire:__subpackages__"],
    deps = [
        "//projects/grimoire/api/auth",
        "@pip//boto3",
        "@pip//botocore",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pgvector",
        "@pip//pillow",
        "@pip//psycopg",
        "@pip//psycopg_binary",
        "@pip//pydantic",
        "@pip//python_multipart",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)

py_test(
    name = "audience_test",
    srcs = [
        "audience_matrix.py",
        "audience_test.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "browser_lane_test",
    srcs = [
        "browser_lane_test.py",
        "sqlite_fixture.py",
    ],
    data = ["//projects/grimoire/web/friends:api_schema"],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/auth",
        "@pip//cryptography",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pyjwt",
        "@pip//pytest",
    ],
)

py_test(
    name = "corpus_friends_test",
    srcs = [
        "corpus_friends_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/grimoire/testing",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The corpus views: the fallback with an invented bundle, then the real Vite
# build of //projects/grimoire/web/corpus.
py_test(
    name = "corpus_web_test",
    srcs = ["corpus_web_test.py"],
    data = ["//projects/grimoire/web/corpus:build"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "dice_test",
    srcs = ["dice_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "explore_test",
    srcs = [
        "explore_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "extract_test",
    srcs = [
        "extract_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
        "@pip//pytest_asyncio",
    ],
)

py_test(
    name = "fact_extraction_test",
    srcs = ["fact_extraction_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "hierarchy_backfill_test",
    srcs = [
        "hierarchy_backfill_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "images_test",
    srcs = ["images_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "inference_test",
    srcs = ["inference_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "ingest_test",
    srcs = [
        "ingest_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "jobs_main_test",
    srcs = ["jobs_main_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "jobs_test",
    srcs = ["jobs_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "journal_test",
    srcs = ["journal_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "library_test",
    srcs = ["library_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "itsaplan_test",
    srcs = ["itsaplan_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "marker_test",
    srcs = ["marker_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "migration_test",
    srcs = [
        "migration_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "models_test",
    srcs = [
        "models_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "play_embedding_predicate_test",
    srcs = [
        "audience_matrix.py",
        "notes_matrix.py",
        "play_embedding_matrix.py",
        "play_embedding_predicate_test.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "public_test",
    srcs = [
        "public_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "resume_test",
    srcs = ["resume_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "router_public_test",
    srcs = [
        "router_public_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "routes_test",
    srcs = [
        "routes_test.py",
        "sqlite_fixture.py",
    ],
    data = ["//projects/grimoire:ARCHITECTURE.md"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "s3_test",
    srcs = ["s3_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "search_test",
    srcs = ["search_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "verifier_test",
    srcs = ["verifier_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "visibility_test",
    srcs = ["visibility_test.py"],
    data = ["reveal-projections.json"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The Postgres tests load one plugin that starts PostgreSQL with pgvector.
[
    py_test(
        name = name,
        size = "medium",
        srcs = [
            name + ".py",
            "postgres_fixture.py",
        ],
        data = ["@postgres_test//:postgres"],
        env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
        target_compatible_with = [
            "@platforms//cpu:x86_64",
            "@platforms//os:linux",
        ],
        deps = [
            ":grimoire",
            "@pip//httpx",
            "@pip//pytest",
        ],
    )
    for name in [
        "aliases_postgres_test",
        "character_facts_postgres_test",
        "data_errors_postgres_test",
        "db_postgres_test",
        "fact_extraction_postgres_test",
        "ingest_postgres_test",
        "join_links_postgres_test",
        "play_embeddings_postgres_test",
        "postgres_fixture_test",
        "search_postgres_test",
        "session_lifecycle_postgres_test",
    ]
]

# The corpus login: the grants of production, on tables that hold campaign rows.
py_test(
    name = "corpus_login_postgres_test",
    size = "medium",
    srcs = [
        "corpus_login_postgres_test.py",
        "postgres_fixture.py",
    ],
    data = [
        "//projects/grimoire/data/resources:grants.sql",
        "@postgres_test//:postgres",
    ],
    env = {
        "GRANTS_SQL": "$(rootpath //projects/grimoire/data/resources:grants.sql)",
        "PYTEST_ADDOPTS": "-p grimoire.postgres_fixture",
    },
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/grimoire/testing",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The platform account tests under //projects/grimoire/api/auth load the plugin.
exports_files(
    [
        "postgres_fixture.py",
        "sqlite_fixture.py",
    ],
    visibility = ["//projects/grimoire:__subpackages__"],
)

# The matrix tests run the generated rows of their SQLite twins on PostgreSQL.
[
    py_test(
        name = name,
        size = "medium",
        srcs = [
            name + ".py",
            "audience_matrix.py",
            "notes_matrix.py",
            "play_embedding_matrix.py",
            "postgres_fixture.py",
        ],
        data = ["@postgres_test//:postgres"],
        env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
        target_compatible_with = [
            "@platforms//cpu:x86_64",
            "@platforms//os:linux",
        ],
        deps = [
            ":grimoire",
            "@pip//httpx",
            "@pip//pytest",
        ],
    )
    for name in [
        "audience_postgres_test",
        "notes_audience_postgres_test",
        "play_embedding_predicate_postgres_test",
    ]
]

# The campaign router tests: one SQLite file per test, no shared fixture.
[
    py_test(
        name = name,
        size = "medium",
        srcs = [name + ".py"],
        data = ["//projects/grimoire:ARCHITECTURE.md"],
        deps = [
            ":grimoire",
            "//projects/grimoire/api/auth",
            "//projects/grimoire/api/grimoire/testing",
            "@pip//fastapi",
            "@pip//httpx",
            "@pip//pytest",
            "@pip//sqlalchemy",
            "@pip//sqlmodel",
        ],
    )
    for name in [
        "acl_test",
        "character_facts_test",
        "fact_extraction_route_test",
        "handouts_test",
        "initiative_test",
        "inventory_audience_test",
        "inventory_test",
        "journal_router_test",
        "notes_test",
        "play_embeddings_test",
        "route_inventory_test",
        "router_test",
        "session_events_test",
        "transcripts_test",
        "voices_test",
    ]
]

py_test(
    name = "off_switches_test",
    srcs = [
        "off_switches_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/auth",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pytest",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)

py_test(
    name = "web_test",
    srcs = ["web_test.py"],
    data = ["//projects/grimoire/web/friends:build"],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/auth",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "notes_audience_test",
    srcs = [
        "audience_matrix.py",
        "notes_audience_test.py",
        "notes_matrix.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The inventory matrix runs its generated rows on PostgreSQL.
py_test(
    name = "inventory_postgres_test",
    size = "medium",
    srcs = [
        "inventory_postgres_test.py",
        "postgres_fixture.py",
    ],
    data = ["@postgres_test//:postgres"],
    env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/grimoire/testing",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The event log test also runs the hub's one-off wipe script.
py_test(
    name = "session_events_postgres_test",
    size = "medium",
    srcs = [
        "postgres_fixture.py",
        "session_events_postgres_test.py",
    ],
    data = [
        "wipe/truncate_derived_tables.sql",
        "@postgres_test//:postgres",
    ],
    env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        ":grimoire",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The character, sheet, grant and search route tests (HOME-1832).
[
    py_test(
        name = name,
        size = "medium",
        srcs = [name + ".py"],
        deps = [
            ":grimoire",
            "//projects/grimoire/api/auth",
            "//projects/grimoire/api/grimoire/testing",
            "@pip//fastapi",
            "@pip//httpx",
            "@pip//pytest",
            "@pip//sqlalchemy",
            "@pip//sqlmodel",
        ],
    )
    for name in [
        "aliases_test",
        "campaign_adventure_test",
        "character_assignment_test",
        "entities_test",
        "feedback_test",
        "grant_reveal_test",
        "knowledge_search_test",
        "library_private_test",
        "sheets_test",
    ]
]

# The Postgres twins of the character, sheet and feedback routes (HOME-1832).
[
    py_test(
        name = name,
        size = "medium",
        srcs = [
            name + ".py",
            "postgres_fixture.py",
        ],
        data = ["@postgres_test//:postgres"],
        env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
        target_compatible_with = [
            "@platforms//cpu:x86_64",
            "@platforms//os:linux",
        ],
        deps = [
            ":grimoire",
            "@pip//fastapi",
            "@pip//httpx",
            "@pip//pytest",
            "@pip//sqlalchemy",
            "@pip//sqlmodel",
        ],
    )
    for name in [
        "character_assignment_postgres_test",
        "feedback_postgres_test",
        "sheet_transition_postgres_test",
    ]
]

# Join links, the anonymous join landing and onboarding: one SQLite file per test.
[
    py_test(
        name = name,
        srcs = [name + ".py"],
        deps = [
            ":grimoire",
            "//projects/grimoire/api/auth",
            "@pip//cryptography",
            "@pip//fastapi",
            "@pip//httpx",
            "@pip//pyjwt",
            "@pip//pytest",
            "@pip//sqlmodel",
        ],
    )
    for name in [
        "join_landing_test",
        "join_links_test",
        "onboarding_test",
    ]
]

# The style of the join landing holds a block of the house kit. This test fails
# when the block differs from the sources of the kit.
kit_block_test(
    name = "join_landing_style_block_test",
    src = "join_landing.css",
)
