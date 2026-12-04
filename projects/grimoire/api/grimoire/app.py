from fastapi import FastAPI

from grimoire.router_public import router

app = FastAPI(openapi_url=None)
app.include_router(router)
