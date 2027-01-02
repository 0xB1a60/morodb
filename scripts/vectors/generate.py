"""Creates the vectors in testdata/vectors with small models. Run it with generate.sh"""

import argparse
import json
import urllib.request
from dataclasses import dataclass
from pathlib import Path

import numpy as np
from PIL import Image

DATASET = "timm/oxford-iiit-pet"
PICTURES_PER_SPECIES = 20
PICTURES_PER_BREED = 2


@dataclass(frozen=True)
class Model:
    repo: str
    revision: str  # exact, so that another run has the same vectors
    kind: str  # static, bert, vision or clip
    dims: int
    license: str
    pooling: str = ""  # of bert: mean or cls

    @property
    def name(self) -> str:
        return self.repo.split("/")[1]


MODELS = [
    Model("minishlab/potion-base-2M", "389b9f64be5aa4ae7a6bc6fe95ef20ce485ae5da", "static", 64, "MIT"),
    Model("minishlab/potion-base-8M", "bf8b056651a2c21b8d2565580b8569da283cab23", "static", 256, "MIT"),
    Model("sentence-transformers/all-MiniLM-L6-v2", "1110a243fdf4706b3f48f1d95db1a4f5529b4d41", "bert", 384, "Apache 2.0", "mean"),
    Model("BAAI/bge-base-en-v1.5", "a5beb1e3e68b9ab74eb54cfd186867f64f240e1a", "bert", 768, "MIT", "cls"),
    Model("WinKawaks/vit-tiny-patch16-224", "77d1485af66b34d4ed0fe95dbb0c60c7496f950b", "vision", 192, "Apache 2.0"),
    Model("facebook/dinov2-small", "ed25f3a31f01632728cabb09d1542f84ab7b0056", "vision", 384, "Apache 2.0"),
    Model("wkcn/TinyCLIP-ViT-8M-16-Text-3M-YFCC15M", "a2a8c6eaa2549ad66eb7c31b85022bf58273a26c", "clip", 512, "MIT"),
]

TEXTS = {
    "refund": [
        "Refunds are paid to the original card within five business days.",
        "You can return an item within 30 days and we will reimburse you.",
        "The charge was reversed because the order was cancelled.",
        "We do not give a reimbursement for opened software.",
        "A credit is added to your account when a product arrives damaged.",
    ],
    "login": [
        "Reset your password with the link we send to your email address.",
        "Your account is locked after five failed sign-in attempts.",
        "Two-factor authentication asks for a code from your phone.",
        "Choose a passphrase with at least twelve characters.",
        "The username is the email address you registered with.",
    ],
    "shipping": [
        "The parcel left our warehouse and arrives on Tuesday.",
        "Track the delivery with the number in the confirmation.",
        "International orders can be held at customs for several days.",
        "The courier leaves a note when nobody is at home.",
        "Express delivery is available for orders placed before noon.",
    ],
    "cat": [
        "The kitten purred on the windowsill and licked its paws.",
        "Cats sleep for most of the day and hunt at dusk.",
        "Our tabby scratches the sofa and ignores the scratching post.",
        "A feline needs a clean litter box.",
        "The Siamese meowed until someone opened the tuna.",
    ],
    "dog": [
        "The puppy fetched the stick and wagged its tail.",
        "Dogs need a long walk every morning.",
        "Our labrador barks at the postman.",
        "A canine learns to sit and stay with treats.",
        "The beagle followed a scent through the forest.",
    ],
    "cooking": [
        "Simmer the tomatoes with garlic and basil for an hour.",
        "Knead the dough and let it rise until it doubles.",
        "Season the soup with salt and a little pepper.",
        "Bake the cake at 180 degrees for forty minutes.",
        "Fry the onions slowly until they are golden.",
    ],
}

# each has to be closest to the texts of its group
TEXT_QUERIES = {
    "refund": "How do I get my money back?",
    "login": "I can't get into my account",
    "shipping": "Where is my package?",
    "cat": "a pet that meows",
    "dog": "a pet that barks",
}

# for the pictures, with the model that has texts and pictures in the same space
PICTURE_QUERIES = {"cat": "a photo of a cat", "dog": "a photo of a dog"}


def download_model(model: Model) -> Path:
    from huggingface_hub import snapshot_download

    # no pickle files, as loading them can run code
    return Path(snapshot_download(model.repo, revision=model.revision, allow_patterns=["*.json", "*.txt", "model.safetensors"],
                                  ignore_patterns=["*/*"]))


def get(url: str) -> bytes:
    with urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "generate-vectors"}), timeout=60) as response:
        return response.read()


def choose_pictures() -> list[dict]:
    """The pictures of the documents and one more of each species, which is a query"""
    chosen = {"cat": [], "dog": []}
    breeds = {}
    offset = 0
    while any(len(pictures) <= PICTURES_PER_SPECIES for pictures in chosen.values()):
        page = json.loads(get(f"https://datasets-server.huggingface.co/rows?dataset={DATASET}&config=default&split=test"
                              f"&offset={offset}&length=100"))
        if not page["rows"]:
            raise SystemExit("the dataset does not have enough pictures")
        names = {f["name"]: f["type"].get("names") for f in page["features"]}
        for entry in page["rows"]:
            row = entry["row"]
            species, breed = names["label_cat_dog"][row["label_cat_dog"]], names["label"][row["label"]]
            if len(chosen[species]) > PICTURES_PER_SPECIES or breeds.get(breed, 0) == PICTURES_PER_BREED:
                continue
            breeds[breed] = breeds.get(breed, 0) + 1
            chosen[species].append({"id": row["image_id"], "species": species, "breed": breed, "url": row["image"]["src"]})
        offset += 100
    return chosen["cat"] + chosen["dog"]


def download_pictures(work: Path) -> list[dict]:
    folder = work / "pictures"
    index = folder / "index.json"
    if index.exists():
        return json.loads(index.read_text())
    folder.mkdir(parents=True, exist_ok=True)
    pictures = choose_pictures()
    for picture in pictures:
        (folder / f"{picture['id']}.jpg").write_bytes(get(picture.pop("url")))
    # last, so that an interrupted download starts again
    index.write_text(json.dumps(pictures, indent=1))
    return pictures


def prepare_picture(picture: Image.Image, config: dict) -> np.ndarray:
    """Resizes, crops and normalizes a picture as the model expects it"""
    picture = picture.convert("RGB")
    size = config["size"]
    if isinstance(size, int):
        size = {"shortest_edge": size} if config.get("do_center_crop") else {"height": size, "width": size}
    if "shortest_edge" in size:
        scale = size["shortest_edge"] / min(picture.size)
        target = (round(picture.width * scale), round(picture.height * scale))
    else:
        target = (size["width"], size["height"])
    picture = picture.resize(target, Image.Resampling(config.get("resample", Image.Resampling.BILINEAR)))
    if config.get("do_center_crop"):
        crop = config["crop_size"]
        width, height = (crop, crop) if isinstance(crop, int) else (crop["width"], crop["height"])
        left, top = (picture.width - width) // 2, (picture.height - height) // 2
        picture = picture.crop((left, top, left + width, top + height))
    pixels = np.asarray(picture, dtype=np.float32) / 255
    pixels = (pixels - np.array(config["image_mean"], dtype=np.float32)) / np.array(config["image_std"], dtype=np.float32)
    return pixels.transpose(2, 0, 1)


class Embedder:
    """The vectors of one model, as the model returns them"""

    def __init__(self, model: Model, path: Path):
        import torch
        from transformers import AutoModel, AutoTokenizer

        self.model, self.torch = model, torch
        if model.kind == "static":
            from model2vec import StaticModel

            self.net = StaticModel.from_pretrained(str(path))
            return
        self.net = AutoModel.from_pretrained(path, use_safetensors=True).eval()
        if model.kind == "bert":
            self.tokenizer = AutoTokenizer.from_pretrained(path)
        else:
            self.config = json.loads((path / "preprocessor_config.json").read_text())
        if model.kind == "clip":
            from tokenizers import Tokenizer

            self.tokenizer = Tokenizer.from_file(str(path / "tokenizer.json"))

    def text(self, text: str) -> np.ndarray:
        if self.model.kind == "static":
            return self.net.encode([text])[0]
        with self.torch.inference_mode():
            if self.model.kind == "clip":
                tokens = self.torch.tensor([self.tokenizer.encode(text).ids])
                size = self.net.config.vision_config.image_size
                # the model needs a picture as well, which has no effect on the vector of the text
                return self.net(input_ids=tokens, pixel_values=self.torch.zeros(1, 3, size, size)).text_embeds[0].numpy()
            tokens = self.tokenizer(text, return_tensors="pt")
            hidden = self.net(**tokens).last_hidden_state[0]
            vector = hidden[0] if self.model.pooling == "cls" else hidden.mean(0)
            return (vector / vector.norm()).numpy()

    def picture(self, picture: Image.Image) -> np.ndarray:
        pixels = self.torch.from_numpy(prepare_picture(picture, self.config))[None]
        with self.torch.inference_mode():
            if self.model.kind == "clip":
                # the model needs a text as well, which has no effect on the vector of the picture
                tokens = self.torch.tensor([self.tokenizer.encode("a photo").ids])
                return self.net(input_ids=tokens, pixel_values=pixels).image_embeds[0].numpy()
            return self.net(pixel_values=pixels).last_hidden_state[0, 0].numpy()


def numbers(vector: np.ndarray, model: Model) -> list[float]:
    """The shortest numbers that are the same float32"""
    if vector.shape != (model.dims,) or not np.isfinite(vector).all() or not vector.any():
        raise SystemExit(f"{model.repo} returned a wrong vector with the shape {vector.shape}")
    return [float(str(n)) for n in vector.astype(np.float32)]


def cosine(a: list[float], b: list[float]) -> float:
    x, y = np.array(a, dtype=np.float64), np.array(b, dtype=np.float64)
    return float(1 - x @ y / (np.linalg.norm(x) * np.linalg.norm(y)))


def add_distances(query: dict, documents: list[dict], group: str) -> None:
    """Adds how far the documents of the group and all others are from the query, which shows what limit a test can use"""
    for name, result in query["models"].items():
        distances = {True: [], False: []}
        for document in documents:
            distances[document[group] == query["finds"]].append(cosine(result["vector"], document["vectors"][name]))
        farthest, closest = max(distances[True]), min(distances[False])
        result["farthest_match"], result["closest_other"] = round(farthest, 6), round(closest, 6)
        # a limit that separates all documents is only possible when they do not overlap
        result["limit"] = round((farthest + closest) / 2, 4) if farthest < closest else None


def write_json(path: Path, rows: list[dict]) -> None:
    # a line for each, as a line for each number is too long to read
    path.write_text("[\n" + ",\n".join(json.dumps(row, ensure_ascii=False) for row in rows) + "\n]\n")


def write_readme(path: Path, models: list[Model]) -> None:
    rows = "\n".join(f"| [{m.repo}](https://huggingface.co/{m.repo}/tree/{m.revision}) | {m.dims} | "
                     f"{dict(static='Texts', bert='Texts', vision='Pictures', clip='Texts and pictures')[m.kind]} | {m.license} |"
                     for m in models)
    path.write_text(f"""# Vectors for tests

Created by [generate.sh](../../scripts/vectors/generate.sh), do not change them by hand.

- `texts.json`: texts with their vectors
- `pictures.json`: the names of cat and dog pictures with their vectors, without the pictures
- `queries.json`: queries with the group of documents they have to find. For each model it has the cosine distance of the
  farthest document of the group and of the closest other one. `limit` is between them, or null when they overlap

| Model | Dimensions | Used for | License |
|---|---|---|---|
{rows}

The pictures are from the [Oxford-IIIT Pet Dataset](https://huggingface.co/datasets/{DATASET}) by Parkhi, Vedaldi, Zisserman
and Jawahar, licensed under CC BY-SA 4.0.
""")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--work", type=Path, required=True, help="folder of the downloads")
    parser.add_argument("--out", type=Path, required=True, help="folder of the vectors")
    parser.add_argument("--skip", action="append", default=[], choices=[m.name for m in MODELS], help="leave a model out")
    parser.add_argument("--download-only", action="store_true")
    args = parser.parse_args()

    models = [m for m in MODELS if m.name not in args.skip]
    paths = {}
    for model in models:
        print(f"downloading {model.repo}", flush=True)
        paths[model] = download_model(model)
    print("downloading pictures", flush=True)
    pictures = download_pictures(args.work)
    if args.download_only:
        return

    texts = [{"id": f"{group}-{i}", "group": group, "text": text, "vectors": {}}
             for group, group_texts in TEXTS.items() for i, text in enumerate(group_texts, 1)]
    text_queries = [{"id": f"text-{group}", "searches": "texts", "finds": group, "text": text, "models": {}}
                    for group, text in TEXT_QUERIES.items()]
    picture_queries = [{"id": f"text-to-picture-{species}", "searches": "pictures", "finds": species, "text": text, "models": {}}
                       for species, text in PICTURE_QUERIES.items()]
    documents, seen = [], set()
    for picture in pictures:
        if picture["species"] in seen:
            documents.append({**picture, "vectors": {}})
            continue
        seen.add(picture["species"])
        picture_queries.append({"id": f"picture-{picture['species']}", "searches": "pictures", "finds": picture["species"],
                                "picture": picture["id"], "models": {}})

    def open_picture(name: str) -> Image.Image:
        return Image.open(args.work / "pictures" / f"{name}.jpg")

    for model in models:
        print(f"running {model.repo}", flush=True)
        embedder = Embedder(model, paths[model])
        if model.kind in ("static", "bert"):
            for text in texts:
                text["vectors"][model.name] = numbers(embedder.text(text["text"]), model)
            for query in text_queries:
                query["models"][model.name] = {"vector": numbers(embedder.text(query["text"]), model)}
            continue
        for document in documents:
            document["vectors"][model.name] = numbers(embedder.picture(open_picture(document["id"])), model)
        for query in picture_queries:
            if "picture" in query:
                vector = embedder.picture(open_picture(query["picture"]))
            elif model.kind == "clip":
                vector = embedder.text(query["text"])
            else:
                continue
            query["models"][model.name] = {"vector": numbers(vector, model)}

    for query in text_queries:
        add_distances(query, texts, "group")
    for query in picture_queries:
        add_distances(query, documents, "species")

    args.out.mkdir(parents=True, exist_ok=True)
    write_json(args.out / "texts.json", texts)
    write_json(args.out / "pictures.json", documents)
    write_json(args.out / "queries.json", text_queries + picture_queries)
    write_readme(args.out / "README.md", models)

    print(f"\n{'query':<24}{'model':<40}{'farthest match':>16}{'closest other':>16}{'limit':>10}")
    for query in text_queries + picture_queries:
        for name, r in query["models"].items():
            print(f"{query['id']:<24}{name:<40}{r['farthest_match']:>16.4f}{r['closest_other']:>16.4f}{r['limit'] or 'overlap':>10}")


if __name__ == "__main__":
    main()
