"""Fail unless the server at argv[1] gives the golden vectors in argv[2].

The kubelet runs this as the startup probe, with the Python of the server image.
argv[2] is the text of golden.json: 1,024 numbers in half precision per input.
"""

import base64
import json
import math
import struct
import sys
from urllib.request import Request, urlopen

MIN_COSINE = 0.999


def cosine(left, right):
    return math.sumprod(left, right) / (math.hypot(*left) * math.hypot(*right))


def main():
    golden = json.loads(sys.argv[2])
    body = json.dumps({"input": list(golden), "model": "voyage-4-nano"}).encode()
    request = Request(
        f"{sys.argv[1]}/v1/embeddings", body, {"Content-Type": "application/json"}
    )
    try:
        with urlopen(request) as response:
            rows = sorted(json.load(response)["data"], key=lambda row: row["index"])
    except OSError as error:
        sys.exit(f"no vectors: {error}")
    for (text, vector), row in zip(golden.items(), rows, strict=True):
        expected = struct.unpack("<1024e", base64.b64decode(vector))
        match = cosine(row["embedding"], expected)
        result = f"cosine {match:.5f} to the golden vector of {text[:40]!r}"
        # A NaN fails this comparison too.
        if not match >= MIN_COSINE:
            sys.exit(result)
        print(result)


if __name__ == "__main__":
    main()
