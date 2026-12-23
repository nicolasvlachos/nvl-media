"""HTTP exchange shared by the Laravel application probes."""


def exchange(connection, method, path, body, headers):
    try:
        connection.request(method, path, body=body, headers=headers)
    except (BrokenPipeError, ConnectionResetError):
        # A server can reject Content-Length while sendall is still writing.
        # Read the queued error once. Never replay a mutation or synthesize a
        # response. Callers still check the exact status, headers and body.
        if body is None:
            raise
        response = connection.getresponse()
        if not 400 <= response.status < 600:
            raise
        return response
    return connection.getresponse()
