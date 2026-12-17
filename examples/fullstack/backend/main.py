import os

from fastapi import FastAPI
from fastapi.responses import PlainTextResponse

VERSION = "1.0.0"

app = FastAPI()


@app.get("/", response_class=PlainTextResponse)
def index() -> str:
    greeting = os.environ.get("GREETING", "hello")
    return f"{greeting} (fullstack backend {VERSION})\n"
