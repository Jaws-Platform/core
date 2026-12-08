"""REST API Gateway IAM event to Beacon's mutually authenticated HTTPS origin."""

import base64
import http.client
import json
import os
import re
import ssl
from pathlib import Path
from tempfile import TemporaryDirectory

import boto3


PATH = re.compile(r"/v1/projects/[A-Za-z0-9][A-Za-z0-9_.-]{0,127}/operations"
                  r"(?:/[a-f0-9-]{36}(?:/(?:events|cancel|approval|claim|report))?)?")
PRINCIPAL = re.compile(r"AROA[A-Z0-9]{12,28}:[A-Za-z0-9_+=,.@-]{2,64}")


def response(code, error):
    return {"statusCode": code, "headers": {"Content-Type": "application/json"},
            "body": json.dumps({"error": error})}


def origin_tls():
    secret = boto3.client("secretsmanager").get_secret_value(SecretId=os.environ["PROXY_TLS_SECRET"])
    material = json.loads(secret["SecretString"])
    context = ssl.create_default_context(cadata=material["server_ca"])
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    with TemporaryDirectory() as directory:
        pem = Path(directory) / "proxy.pem"
        pem.write_text(material["client_pem"])
        context.load_cert_chain(pem)
    return context


def handler(event, _context):
    # IAM on the REST API authenticates callers. Never copy client headers into the origin request.
    request = event.get("requestContext", {})
    identity = request.get("identity", {})
    principal = identity.get("caller") or ""
    if (request.get("apiId") != os.environ["API_ID"] or request.get("stage") != os.environ["API_STAGE"]
            or identity.get("vpceId") != os.environ["API_ENDPOINT"] or not PRINCIPAL.fullmatch(principal)):
        return response(403, "forbidden")

    method, path = event.get("httpMethod"), event.get("path", "")
    if method not in {"GET", "POST"} or not PATH.fullmatch(path) or event.get("queryStringParameters"):
        return response(404, "route_not_found")
    try:
        body = (event.get("body") or "").encode()
        if event.get("isBase64Encoded"):
            body = base64.b64decode(body, validate=True)
    except (AttributeError, ValueError):
        return response(400, "invalid_request")
    if len(body) > 16384 or (method == "GET" and body):
        return response(400, "invalid_request")

    origin = http.client.HTTPSConnection(os.environ["BEACON_HOST"], 8443, timeout=6, context=origin_tls())
    try:
        origin.request(method, path, body, {"Content-Type": "application/json", "X-JAWS-Principal": principal})
        reply = origin.getresponse()
        payload = reply.read(1024 * 1024 + 1)
        if len(payload) > 1024 * 1024:
            return response(502, "origin_response_too_large")
        return {"statusCode": reply.status, "headers": {"Content-Type": "application/json"}, "body": payload.decode()}
    except (OSError, http.client.HTTPException, UnicodeError):
        return response(502, "origin_unavailable")
    finally:
        origin.close()
