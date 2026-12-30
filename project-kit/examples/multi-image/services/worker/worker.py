from urllib.request import urlopen


def parse_job(body):
    job = body.decode("utf-8").strip()
    if job != "reindex":
        raise ValueError(f"unexpected job: {job}")
    return job


def fetch_job():
    with urlopen("http://api:8080/jobs/next", timeout=1) as response:
        return parse_job(response.read())


if __name__ == "__main__":
    print(f"received {fetch_job()}")
