# The first target is help; build, vet and the rest come from a loop.
FANOUT := build vet

define fanout
$(1):
	@true
endef

.PHONY: help
help:
	@echo "usage: make <target>"

$(foreach t,$(FANOUT),$(eval $(call fanout,$(t))))

test:
	@true
