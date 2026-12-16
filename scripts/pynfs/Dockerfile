# pynfs, the NFSv4 protocol test suite of the Linux NFS developers.
FROM python:3.11-slim-bookworm
ARG PYNFS_REF=cd4701827a8261fedbfb4c6e39029fb9671321a6
RUN apt-get update \
    && apt-get install -y --no-install-recommends git gcc libc6-dev libkrb5-dev krb5-config \
    && rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir ply gssapi
RUN git clone git://git.linux-nfs.org/projects/cdmackay/pynfs.git /pynfs \
    && cd /pynfs && git checkout "$PYNFS_REF" && git rev-parse HEAD >/pynfs/REVISION \
    && python setup.py build
COPY --chmod=755 serverhelper.sh /serverhelper.sh
WORKDIR /pynfs/nfs4.1
ENTRYPOINT ["python", "testserver.py"]
