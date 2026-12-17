import os
import time

VERSION = "1.0.0"


def main() -> None:
    greeting = os.environ.get("GREETING", "hello")
    while True:
        print(f"{greeting} (worker {VERSION}) tick", flush=True)
        time.sleep(5)


if __name__ == "__main__":
    main()
