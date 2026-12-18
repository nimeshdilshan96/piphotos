CC ?= cc
CFLAGS ?= -O3 -std=c11 -Wall -Wextra -Wno-unused-function -pthread

.PHONY: local linux-arm64-static clean

local: siglip2_tagger.c stb_image.h
	$(CC) $(CFLAGS) siglip2_tagger.c -o siglip2-tagger -lm

linux-arm64-static: siglip2_tagger.c stb_image.h
	gcc -O3 -std=c11 -march=armv8.2-a+dotprod -static -pthread siglip2_tagger.c -o siglip2-tagger-linux-arm64 -lm

clean:
	rm -f siglip2-tagger siglip2-tagger-linux-arm64
