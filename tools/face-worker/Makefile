CC ?= cc
CFLAGS ?= -O3 -std=c11 -Wall -Wextra -Wno-unused-function

.PHONY: local linux-arm64-static clean

local: face_worker.c ../siglip2-tagger/stb_image.h
	$(CC) $(CFLAGS) face_worker.c -o face-worker -lm

linux-arm64-static: face_worker.c ../siglip2-tagger/stb_image.h
	gcc -O3 -std=c11 -march=armv8.2-a+dotprod -static face_worker.c -o face-worker-linux-arm64 -lm

clean:
	rm -f face-worker face-worker-linux-arm64
