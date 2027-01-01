# Tiny test image for the Floci seeding helpers: it sleeps, or, when built with
# EXIT_CODE, exits with that code right away (a crashing service). MARKER makes
# the content (and so the digest) differ between builds.
FROM busybox:1.38.0@sha256:850f8d5ddea5167d5818f023fbbf809d9dcffc9d3c844e597e26b27b401ab7d5
ARG MARKER=default
ARG EXIT_CODE=
ENV AWSTEST_EXIT_CODE=$EXIT_CODE
RUN echo "$MARKER" > /marker
CMD ["sh", "-c", "if [ -n \"$AWSTEST_EXIT_CODE\" ]; then exit \"$AWSTEST_EXIT_CODE\"; fi; exec sleep 3600"]
