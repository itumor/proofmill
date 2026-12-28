# Two scanners have no usable image of their own. Build both before the first job:
#   docker build --target bandit  -t proofmill/bandit:1.9.4   packs/images
#   docker build --target browser -t proofmill/browser:1.66.1 packs/images

FROM python:3.12-slim@sha256:5b5fe805d367f8f5a359ded6ab2652b7f9a206453ee6ee789c0045ba6ec15016 AS bandit
COPY bandit.txt /tmp/
RUN pip install --no-cache-dir --only-binary=:all: -r /tmp/bandit.txt

FROM mcr.microsoft.com/playwright/python:v1.66.1-noble@sha256:1d5f6a9023d01cfbde83df74ac04bd7993bdde2ca3533ae78d1d06db8a2bc9f2 AS browser
COPY browser.txt /tmp/
RUN pip install --no-cache-dir --only-binary=:all: --break-system-packages -r /tmp/browser.txt
