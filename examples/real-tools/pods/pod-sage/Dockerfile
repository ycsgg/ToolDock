# syntax=docker/dockerfile:1.7
# SageMath 10.10 ToolDock Pod (official conda-forge distribution via micromamba; no apt)
# Portable across linux/arm64 and linux/amd64.
# Installs sagelib=10.10 + full headless CAS/crypto math stack + c-compiler (for ECL/Maxima & Cython),
# omitting GUI/R/Java/Jupyter/LaTeX bloat.
FROM mambaorg/micromamba:debian12-slim

USER root
ENTRYPOINT []
CMD ["bash"]

ENV MAMBA_ROOT_PREFIX=/opt/conda \
    CONDA_PREFIX=/opt/sage \
    MAXIMA_USERDIR=/opt/sage/share/maxima-cache \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8 \
    PYTHONUTF8=1

RUN micromamba create -y -p /opt/sage -c conda-forge --override-channels \
      sagelib=10.10 \
      python=3.12 \
      c-compiler \
      fpylll \
      numpy \
      scipy \
      sympy \
      maxima \
      flintqs \
      conway-polynomials \
      gap-defaults \
      cvxopt \
      networkx \
      sagemath-db-elliptic-curves \
      sagemath-db-graphs \
      sagemath-db-polytopes \
      sagemath-db-combinatorial-designs \
      zn_poly \
      palp \
      gfan \
      pycryptodome \
      z3-solver \
      pip && \
    micromamba clean --all --yes && \
    rm -rf /opt/conda/pkgs /root/.cache /root/.mamba /tmp/*

COPY sage-wrapper.sh /usr/bin/sage
RUN chmod 755 /usr/bin/sage && \
    ln -sf /usr/bin/sage /usr/local/bin/sage && \
    mkdir -p /opt/sage/share/maxima-cache && \
    /usr/bin/sage -c "x = var('x'); assert integrate(sin(x)^2, x, 0, pi) == pi/2" && \
    chmod -R a+rwX /opt/sage/share/maxima-cache && \
    rm -rf /tmp/.sage /tmp/.matplotlib /tmp/.ipython /tmp/*

ENV PATH="/opt/sage/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
