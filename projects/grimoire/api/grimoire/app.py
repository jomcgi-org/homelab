from fastapi import FastAPI, Response

from grimoire.admission import router as admission_router
from grimoire.corpus_web import router as web_router
from grimoire.data_errors import answer_bad_values
from grimoire.router_public import router

# The only body is the Turnstile token, which has at most 2,048 characters.
app = FastAPI(openapi_url=None, max_body_size=64 * 1024)
answer_bad_values(app)
app.include_router(router)
app.include_router(admission_router)
# Last: the bundle's catch-all must not shadow an API route.
app.include_router(web_router)


@app.middleware("http")
async def private_cache(request, call_next):
    response = await call_next(request)
    # Only a served bundle asset keeps its own header: its name is a hash.
    if not (request.url.path.startswith("/assets/") and response.status_code == 200):
        response.headers["Cache-Control"] = "private, no-store"
    return response


@app.exception_handler(Exception)
async def server_error(request, exc):
    return Response(
        "Internal Server Error",
        status_code=500,
        headers={"Cache-Control": "private, no-store"},
    )
