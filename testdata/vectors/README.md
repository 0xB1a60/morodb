# Vectors for tests

Created by [generate.sh](../../scripts/vectors/generate.sh), do not change them by hand.

- `texts.json`: texts with their vectors
- `pictures.json`: the names of cat and dog pictures with their vectors, without the pictures
- `queries.json`: queries with the group of documents they have to find. For each model it has the cosine distance of the
  farthest document of the group and of the closest other one. `limit` is between them, or null when they overlap

| Model | Dimensions | Used for | License |
|---|---|---|---|
| [minishlab/potion-base-2M](https://huggingface.co/minishlab/potion-base-2M/tree/389b9f64be5aa4ae7a6bc6fe95ef20ce485ae5da) | 64 | Texts | MIT |
| [minishlab/potion-base-8M](https://huggingface.co/minishlab/potion-base-8M/tree/bf8b056651a2c21b8d2565580b8569da283cab23) | 256 | Texts | MIT |
| [sentence-transformers/all-MiniLM-L6-v2](https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2/tree/1110a243fdf4706b3f48f1d95db1a4f5529b4d41) | 384 | Texts | Apache 2.0 |
| [BAAI/bge-base-en-v1.5](https://huggingface.co/BAAI/bge-base-en-v1.5/tree/a5beb1e3e68b9ab74eb54cfd186867f64f240e1a) | 768 | Texts | MIT |
| [WinKawaks/vit-tiny-patch16-224](https://huggingface.co/WinKawaks/vit-tiny-patch16-224/tree/77d1485af66b34d4ed0fe95dbb0c60c7496f950b) | 192 | Pictures | Apache 2.0 |
| [facebook/dinov2-small](https://huggingface.co/facebook/dinov2-small/tree/ed25f3a31f01632728cabb09d1542f84ab7b0056) | 384 | Pictures | Apache 2.0 |
| [wkcn/TinyCLIP-ViT-8M-16-Text-3M-YFCC15M](https://huggingface.co/wkcn/TinyCLIP-ViT-8M-16-Text-3M-YFCC15M/tree/a2a8c6eaa2549ad66eb7c31b85022bf58273a26c) | 512 | Texts and pictures | MIT |

The pictures are from the [Oxford-IIIT Pet Dataset](https://huggingface.co/datasets/timm/oxford-iiit-pet) by Parkhi, Vedaldi, Zisserman
and Jawahar, licensed under CC BY-SA 4.0.
