"""Visible items in a single-entity or grouped knowledge reveal."""


def reveal_items(body: dict) -> list[dict]:
    items = body.get("reveals", [body])
    removed = body.get("retracted_entity_ids", [])
    # A retraction in a wrong form may name any item, so it hides all of them.
    if not isinstance(items, list) or not isinstance(removed, list):
        return []
    return [
        item
        for item in items
        if isinstance(item, dict)
        and isinstance(item.get("entity_id"), str)
        and item["entity_id"] not in removed
    ]
