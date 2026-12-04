import os

DEFAULT_MODEL = "deepseek/deepseek-v4-flash"

BOOK_KIND: dict[str, str] = {
    "monster-manual": "bestiary",
    "players-handbook-2024": "rulebook",
    "dungeon-masters-guide-2024": "rulebook",
    "deep-magic-5e": "spellbook",
    "vault-of-magic": "magic-items",
    "explorers-guide-to-wildemount": "setting-guide",
    "sword-coast-adventurers-guide": "setting-guide",
    "curse-of-strahd": "adventure",
    "lost-mine-of-phandelver": "adventure",
    "rime-of-the-frostmaiden": "adventure",
    "storm-kings-thunder": "adventure",
    "waterdeep-dragon-heist": "adventure",
    "planescape-adventures-in-the-multiverse": "adventure",
    "candlekeep-mysteries": "adventure-anthology",
    "tales-from-the-yawning-portal": "adventure-anthology",
    "keys-from-the-golden-vault": "adventure-anthology",
    "ghosts-of-saltmarsh": "adventure-anthology",
    "tomb-of-annihilation": "adventure",
    "descent-into-avernus": "adventure",
    "the-wild-beyond-the-witchlight": "adventure",
    "waterdeep-dungeon-of-the-mad-mage": "adventure",
    # Dragon/giant compendia share Mordenkainen's lore + player options +
    # bestiary shape; the bestiary stat-block rule only fires on chunks that
    # actually are stat-block entries, so it is safe for their mixed chapters.
    "fizbans-treasury-of-dragons": "bestiary",
    "bigby-presents-glory-of-giants": "bestiary",
    # Majority lore/locations/items around the Deck of Many Things; the
    # bestiary appendix is a minority of the book.
    "the-book-of-many-things": "setting-guide",
}

_BOOK_KIND_PREFIXES: tuple[tuple[str, str], ...] = (
    ("tome-of-beasts", "bestiary"),
    ("mordenkainen", "bestiary"),
    ("xanthars", "rulebook"),
    ("tashas", "rulebook"),
    ("system-reference", "rulebook"),
    ("eberron", "setting-guide"),
    ("sword-coast", "setting-guide"),
)


def book_kind(book_id: str) -> str | None:
    """Curated genre for a book slug, or None when unmapped (title-only context).

    Exact ``BOOK_KIND`` match first, then a known prefix family; never guesses a
    genre for an unrecognized slug.
    """
    kind = BOOK_KIND.get(book_id)
    if kind is not None:
        return kind
    for prefix, k in _BOOK_KIND_PREFIXES:
        if book_id.startswith(prefix):
            return k
    return None


ACTIVE_PROMPT_VERSION = os.environ.get("GRIMOIRE_PROMPT_VERSION", "v6")


def current_extraction_key() -> tuple[str, str]:
    """The ``(model, prompt_version)`` marker key the extraction pass writes right
    now (env override or DEFAULT_MODEL, active prompt-version label).

    Read paths that report extraction coverage (grimoire.library) count
    ``chunk_extraction`` rows under exactly this key, so a book's "extracted"
    count reflects the live model + prompt version: bumping either resets
    coverage to zero the same way it makes every chunk pending again in
    ``_select_pending_chunks``.
    """
    model = os.environ.get("GRIMOIRE_EXTRACT_MODEL", DEFAULT_MODEL)
    return model, ACTIVE_PROMPT_VERSION
