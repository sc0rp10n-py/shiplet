import os

from fastapi import FastAPI
from fastapi.responses import PlainTextResponse

VERSION = "1.0.0"

app = FastAPI()


@app.get("/", response_class=PlainTextResponse)
def index() -> str:
    greeting = os.environ.get("GREETING", "hello")
    has_db = "yes" if os.environ.get("DATABASE_URL") else "no"
    return f"{greeting} (compose api {VERSION}, database configured: {has_db})\n"
