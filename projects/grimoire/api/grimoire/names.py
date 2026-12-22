"""Entity name patterns and ranking shared by extraction, alias review and search."""

import re

from sqlalchemy import case, func

from grimoire.models import Entity

# A map-key / catalog prefix on a heading-derived name: an optional 1-2 letter
# area code, digits, an optional trailing letter, then "." or ":" and a space
# (e.g. "L17. ", "P2. ", "17. ", "A1: "). Stripped so "L17. Surgery" dedupes with
# "Surgery" (spec #3 map-key defect). Conservative: it must have a digit and a
# delimiter+space, so real names ("St. Cuthbert") are left alone.
MAP_KEY_PREFIX_RE = re.compile(r"^[A-Za-z]{0,2}\d+[A-Za-z]?[.:]\s+")
LEADING_ARTICLE_RE = re.compile(r"^(the|a|an)\s+", re.IGNORECASE)
# Curly quotes / apostrophes -> straight, so "Uk’otoa" dedupes with "Uk'otoa".
QUOTE_NORMALIZE = {"‘": "'", "’": "'", "“": '"', "”": '"'}


def closest_name_first(query: str) -> tuple:
    """ORDER BY terms for entities whose name contains ``query`` in any case.

    The exact name goes first, then names that start with the query, then the
    rest. So a page limit cannot cut off the name that was asked for.
    """
    name, query = func.lower(Entity.name), query.lower()
    rank = case(
        (name == query, 0), (name.startswith(query, autoescape=True), 1), else_=2
    )
    return rank, Entity.name, Entity.id
