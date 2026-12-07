"""The embedding client seam for the campaign routes.

``grimoire.inference`` holds the client the hub kept in its shared embedding
module. A route takes the client through ``get_embedding_client``, so a test
can override it.
"""

from grimoire.inference import EmbeddingClient

__all__ = ["EmbeddingClient", "get_embedding_client"]


def get_embedding_client() -> EmbeddingClient:
    """Return an embedding client instance (DI seam for tests)."""
    return EmbeddingClient()
