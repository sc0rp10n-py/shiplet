import os

from flask import Flask, Response

VERSION = "1.0.0"

app = Flask(__name__)


@app.get("/")
def index():
    greeting = os.environ.get("GREETING", "hello")
    return Response(f"{greeting} (flask-single {VERSION})\n", mimetype="text/plain")
