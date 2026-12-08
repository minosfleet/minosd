# The protocol model of the agent link (README-link-protocol.md) and the
# targets that check it with TLC. Included by the Makefile; it is a file of
# its own so that the model-check workflow can run when this changes and
# not on every change of the Makefile.
#
# tla2tools.jar is downloaded into .tools/ and refused unless its sha256 is
# the pinned one. When MINOSD_DOWNLOAD_CACHE names a directory (the
# project's own CI runner mounts one read-only), a copy found there at
# tla2tools-<version>/tla2tools.jar is taken instead of a download and held
# against the same pin. It runs in a Java container pinned by digest and
# started without a network: Java is not needed on the host. The digest is
# that of the multi-platform image index (amd64 and arm64) of the tag named
# in the comment.
TLA_VERSION    := 1.7.4
TLA_JAR_SHA256 := 936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
TLA_JAR_URL    := https://github.com/tlaplus/tlaplus/releases/download/v$(TLA_VERSION)/tla2tools.jar
TLA_JAR        := .tools/tla2tools-$(TLA_VERSION)/tla2tools.jar
TLA_JAR_CACHED := $(if $(MINOSD_DOWNLOAD_CACHE),$(MINOSD_DOWNLOAD_CACHE)/tla2tools-$(TLA_VERSION)/tla2tools.jar)
# eclipse-temurin:21.0.13_9-jre-alpine-3.24
JAVA_IMAGE     := eclipse-temurin@sha256:ac05c3c42b7c2f1a52c9bd52f01041fa1958231b15ebeae7420429cbc5baf474
MODEL_CHECK    := TLA_JAR=$(TLA_JAR) JAVA_IMAGE=$(JAVA_IMAGE) docs/design/link-protocol-check.sh

.PHONY: model-check model-check-mutants model-check-selftest tla-jar

# The jar is held against the pinned checksum on every run, a copy that is
# already there included: a cached file is not trusted because it is there.
# A file that does not match is deleted, never run. The computed checksum is
# compared with the pin as text: "sha256sum -c" of macOS only warns about a
# malformed checksum line and reports success. A copy in the download cache
# that does not match is left where it is (the cache is read-only) and the
# jar is downloaded instead.
tla-jar:
	@mkdir -p $(dir $(TLA_JAR))
	@if [ ! -f $(TLA_JAR) ] && [ -n "$(TLA_JAR_CACHED)" ] && [ -f "$(TLA_JAR_CACHED)" ]; then \
	  cp "$(TLA_JAR_CACHED)" $(TLA_JAR).download || exit 1; \
	  got=$$($(SHA256SUM) < $(TLA_JAR).download | cut -d' ' -f1); \
	  if [ "$${#got}" -eq 64 ] && [ "$$got" = "$(TLA_JAR_SHA256)" ]; then \
	    mv $(TLA_JAR).download $(TLA_JAR) || exit 1; \
	    echo "tla-jar: taken from the download cache $(TLA_JAR_CACHED)"; \
	  else \
	    rm -f $(TLA_JAR).download; \
	    echo "tla-jar: the copy in the download cache $(TLA_JAR_CACHED) does not have the pinned sha256; downloading"; fi; fi; \
	if [ ! -f $(TLA_JAR) ]; then \
	  curl -fsSL --retry 3 -o $(TLA_JAR).download $(TLA_JAR_URL) || exit 1; \
	  mv $(TLA_JAR).download $(TLA_JAR) || exit 1; fi; \
	got=$$($(SHA256SUM) < $(TLA_JAR) | cut -d' ' -f1); \
	if [ "$${#got}" -ne 64 ] || [ "$$got" != "$(TLA_JAR_SHA256)" ]; then \
	  rm -f $(TLA_JAR); \
	  echo "tla-jar: $(TLA_JAR) does not have the pinned sha256 and was deleted; run again to download it"; \
	  exit 1; fi

# Every configuration in docs/design/link-protocol-configs.tsv must end with
# the TLC exit status the table expects: 0 where the properties must hold,
# 13 for the one configuration that shows a stated limit.
model-check: tla-jar
	$(MODEL_CHECK) configs

# Every broken variant in docs/design/link-protocol-mutants/mutants.tsv must
# make TLC fail with the status the table expects, for the property its row
# names: 12 for a safety property, 13 for a liveness property, 10 for a
# false assumption. A variant that passes, or fails in another way, fails
# the target, and so does a property or a rule that no variant covers.
model-check-mutants: tla-jar
	$(MODEL_CHECK) mutants

# The check script and the tla-jar target must be able to fail: every case
# breaks one thing in a copy and requires a refusal. No TLC and no Docker:
# a stub stands in.
model-check-selftest:
	docs/design/link-protocol-check-test.sh

# The model of the agent's request run (docs/design/README-request-run.md):
# its configurations must hold, and each broken variant in
# request-run-mutants/ must break the invariant its row names. Same jar and
# Java image as the link's model.
.PHONY: model-check-run
model-check-run: tla-jar
	TLA_JAR=$(TLA_JAR) JAVA_IMAGE=$(JAVA_IMAGE) REQUEST_RUN_ROWS='$(ROWS)' docs/design/request-run-check.sh configs
	TLA_JAR=$(TLA_JAR) JAVA_IMAGE=$(JAVA_IMAGE) REQUEST_RUN_ROWS='$(ROWS)' docs/design/request-run-check.sh mutants
