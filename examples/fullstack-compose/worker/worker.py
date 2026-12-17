import os
import time

VERSION = "1.0.0"

while True:
    print(f"{os.environ.get('GREETING', 'hello')} (compose worker {VERSION}) tick", flush=True)
    time.sleep(5)
