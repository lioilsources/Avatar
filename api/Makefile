.PHONY: run run-api run-worker build docker test lint workflows tunnel deploy-scripts clean

# Vývoj proti ComfyUI na DGX Sparku přes SSH tunel:
#   make tunnel   (v jednom terminálu)
#   make run      (v druhém) — režim local: API i worker v jednom procesu
#
# Produkční tvar lokálně (API bez GPU + samostatný worker přes broker):
#   make run-api     (v jednom terminálu)
#   make run-worker  (v druhém; bere lease přes sparkctl a otevírá si tunel sám)

AVATAR_DATA_DIR    ?= ../data
AVATAR_STORAGE_DIR ?= ./storage
AVATAR_COMFY_URL   ?= http://127.0.0.1:18188
SPARK              ?= spark
DEV_WORKER_TOKEN   ?= dev-worker-token

run:
	AVATAR_MODE=local \
	AVATAR_DATA_DIR=$(AVATAR_DATA_DIR) \
	AVATAR_STORAGE_DIR=$(AVATAR_STORAGE_DIR) \
	AVATAR_COMFY_URL=$(AVATAR_COMFY_URL) \
	AVATAR_TRAIN_SSH_HOST=$(SPARK) \
	go run ./cmd/avatar-api

run-api:
	AVATAR_MODE=api WORKER_TOKEN=$(DEV_WORKER_TOKEN) \
	AVATAR_DATA_DIR=$(AVATAR_DATA_DIR) \
	AVATAR_STORAGE_DIR=$(AVATAR_STORAGE_DIR) \
	go run ./cmd/avatar-api

run-worker:
	AVATAR_MODE=worker WORKER_TOKEN=$(DEV_WORKER_TOKEN) \
	AVATAR_API_URL=http://127.0.0.1:8092 \
	AVATAR_SPARK_HOST=$(SPARK) \
	go run ./cmd/avatar-api

# Tunel na ComfyUI, který běží host-native na sparku (:8188), a na vision
# model pro rysy ze selfie (:8041, služba vl brokeru).
tunnel:
	ssh -N -L 18188:127.0.0.1:8188 -L 18041:127.0.0.1:8041 $(SPARK)

# Trénovací a vyhodnocovací skripty musí být na stroji s GPU.
deploy-scripts:
	ssh $(SPARK) 'mkdir -p ~/avatar/work ~/Code/ComfyUI/models/loras/avatar'
	scp ../scripts/train_lora_sdxl.py ../scripts/eval_similarity.py $(SPARK):~/avatar/

build:
	CGO_ENABLED=0 go build -o bin/avatar-api ./cmd/avatar-api
	CGO_ENABLED=0 go build -o bin/rajon-pack ./cmd/rajon-pack

# Image pro JODU (kontext je kořen repa kvůli data/).
docker:
	docker build -f Dockerfile -t avatar-api:latest ..

test:
	go test ./...

lint:
	go vet ./...
	gofmt -l . | grep -v '^$$' && exit 1 || true

# Vygeneruje referenční ComfyUI grafy do data/workflows/ — dají se otevřít
# přímo v ComfyUI a ladit ručně.
workflows:
	go run ./tools/dumpworkflow -data $(AVATAR_DATA_DIR) -out $(AVATAR_DATA_DIR)/workflows

clean:
	rm -rf bin storage

# --- Fáze 1: měření podobnosti -----------------------------------------
# Vyžaduje `make deploy-scripts` a natrénovanou LoRA na Sparku.
eval-setup:
	ssh $(SPARK) 'python3 -m venv ~/avatar/venv-face && ~/avatar/venv-face/bin/pip install -q mediapipe pillow'
	ssh $(SPARK) 'cd ~/avatar && test -f blaze_face_short_range.tflite || wget -q https://storage.googleapis.com/mediapipe-models/face_detector/blaze_face_short_range/float16/1/blaze_face_short_range.tflite'
