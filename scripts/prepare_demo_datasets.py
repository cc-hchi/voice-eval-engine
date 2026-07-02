#!/usr/bin/env python3
"""Prepare tiny demo and smoke-test datasets for the local eval service."""

from __future__ import annotations

import argparse
import json
import shutil
import subprocess
import sys
import tempfile
import urllib.request
from pathlib import Path
from typing import Any


REPO_ROOT = Path(__file__).resolve().parents[1]
DEFAULT_DATA_DIR = REPO_ROOT / "data" / "datasets"
DEFAULT_EXAMPLES_DIR = REPO_ROOT / "examples"

FLEURS_DATASET = "google/fleurs"
FLEURS_SPLIT_CANDIDATES = ("validation", "dev")
FLEURS_LANGUAGES = [
    ("en_us", "en"),
    ("cmn_hans_cn", "zh-CN"),
]

FSDD_DIGITS = [
    ("0", "zero"),
    ("1", "one"),
    ("2", "two"),
]
FSDD_RAW_BASE = (
    "https://raw.githubusercontent.com/Jakobovski/"
    "free-spoken-digit-dataset/master/recordings"
)


def main() -> int:
    args = parse_args()
    data_dir = args.data_dir.resolve()
    examples_dir = args.examples_dir.resolve()

    require_ffmpeg()
    data_dir.mkdir(parents=True, exist_ok=True)
    examples_dir.mkdir(parents=True, exist_ok=True)

    fsdd_samples = prepare_fsdd(data_dir, args.force)
    write_submit_json(examples_dir / "submit-fsdd-smoke.json", fsdd_samples)

    if args.skip_fleurs:
        print("Skipped FLEURS export.")
    else:
        fleurs_samples = prepare_fleurs(data_dir, args.fleurs_per_language, args.force)
        write_submit_json(examples_dir / "submit-fleurs-demo.json", fleurs_samples)

    print("Prepared dataset files under:")
    print(f"  {data_dir}")
    print("Prepared submit JSON files:")
    print(f"  {examples_dir / 'submit-fsdd-smoke.json'}")
    if not args.skip_fleurs:
        print(f"  {examples_dir / 'submit-fleurs-demo.json'}")
    return 0


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data-dir", type=Path, default=DEFAULT_DATA_DIR)
    parser.add_argument("--examples-dir", type=Path, default=DEFAULT_EXAMPLES_DIR)
    parser.add_argument("--fleurs-per-language", type=int, default=2)
    parser.add_argument("--skip-fleurs", action="store_true")
    parser.add_argument("--force", action="store_true", help="overwrite existing audio outputs")
    return parser.parse_args()


def require_ffmpeg() -> None:
    missing = [name for name in ("ffmpeg", "ffprobe") if shutil.which(name) is None]
    if missing:
        joined = ", ".join(missing)
        raise SystemExit(f"Missing required audio tool(s): {joined}")


def prepare_fsdd(data_dir: Path, force: bool) -> list[dict[str, Any]]:
    recordings_dir = data_dir / "free-spoken-digit-dataset" / "recordings"
    recordings_dir.mkdir(parents=True, exist_ok=True)

    samples: list[dict[str, Any]] = []
    for digit, word in FSDD_DIGITS:
        filename = f"{digit}_jackson_0.wav"
        path = recordings_dir / filename
        if force or not path.exists():
            url = f"{FSDD_RAW_BASE}/{filename}"
            download(url, path)
        samples.append(
            {
                "id": f"fsdd-{word}-jackson-0",
                "audio_path": str(path.resolve()),
                "language": "en",
                "ground_truth": word,
                "tags": ["smoke", "fsdd", "digit"],
            }
        )
    write_manifest(
        data_dir / "free-spoken-digit-dataset" / "smoke-manifest.json",
        {
            "source": "free-spoken-digit-dataset",
            "source_url": "https://github.com/Jakobovski/free-spoken-digit-dataset",
            "samples": samples_for_manifest(samples),
        },
    )
    return samples


def prepare_fleurs(data_dir: Path, per_language: int, force: bool) -> list[dict[str, Any]]:
    if per_language <= 0:
        return []
    try:
        from datasets import Audio, load_dataset
    except ImportError as exc:
        raise SystemExit(
            "Missing Python dependency 'datasets'. Install with:\n"
            "  python3 -m pip install -r scripts/requirements-datasets.txt"
        ) from exc

    out_dir = data_dir / "fleurs-demo"
    out_dir.mkdir(parents=True, exist_ok=True)
    samples: list[dict[str, Any]] = []

    with tempfile.TemporaryDirectory(prefix="fleurs-export-") as tmp:
        tmp_dir = Path(tmp)
        for config_name, language in FLEURS_LANGUAGES:
            dataset, split_name = load_fleurs_stream(load_dataset, config_name)
            print(f"Loading {FLEURS_DATASET}/{config_name} split={split_name} streaming...")
            dataset = dataset.cast_column("audio", Audio(decode=False))
            lang_dir = out_dir / config_name
            lang_dir.mkdir(parents=True, exist_ok=True)

            exported = 0
            for row in dataset:
                index = exported + 1
                sample_id = f"fleurs-{config_name}-{index:02d}"
                wav_path = lang_dir / f"{sample_id}.wav"
                if force or not wav_path.exists():
                    export_audio(row["audio"], wav_path, tmp_dir, sample_id)
                ground_truth = transcript_text(row)
                samples.append(
                    {
                        "id": sample_id,
                        "audio_path": str(wav_path.resolve()),
                        "language": language,
                        "ground_truth": ground_truth,
                        "tags": ["demo", "fleurs", config_name],
                    }
                )
                exported += 1
                if exported >= per_language:
                    break

            if exported < per_language:
                raise SystemExit(
                    f"Only exported {exported} sample(s) for {config_name}; "
                    f"expected {per_language}."
                )

    write_manifest(
        out_dir / "manifest.json",
        {
            "source": FLEURS_DATASET,
            "split_candidates": list(FLEURS_SPLIT_CANDIDATES),
            "samples_per_language": per_language,
            "languages": [
                {"config": config_name, "language": language}
                for config_name, language in FLEURS_LANGUAGES
            ],
            "samples": samples_for_manifest(samples),
        },
    )
    return samples


def samples_for_manifest(samples: list[dict[str, Any]]) -> list[dict[str, Any]]:
    out: list[dict[str, Any]] = []
    for sample in samples:
        item = dict(sample)
        path = Path(str(item["audio_path"]))
        try:
            item["audio_path"] = path.resolve().relative_to(REPO_ROOT).as_posix()
        except ValueError:
            item["audio_path"] = str(path)
        out.append(item)
    return out


def load_fleurs_stream(load_dataset: Any, config_name: str) -> tuple[Any, str]:
    last_error: Exception | None = None
    for split_name in FLEURS_SPLIT_CANDIDATES:
        try:
            dataset = load_dataset(
                FLEURS_DATASET,
                config_name,
                split=split_name,
                streaming=True,
            )
            return dataset, split_name
        except ValueError as exc:
            if "Bad split" not in str(exc):
                raise
            last_error = exc
    raise SystemExit(f"Unable to load a supported FLEURS split: {last_error}")


def transcript_text(row: dict[str, Any]) -> str:
    for key in ("raw_transcription", "transcription"):
        value = row.get(key)
        if isinstance(value, str) and value.strip():
            return value.strip()
    raise SystemExit("FLEURS row is missing transcription text")


def export_audio(audio: dict[str, Any], wav_path: Path, tmp_dir: Path, sample_id: str) -> None:
    wav_path.parent.mkdir(parents=True, exist_ok=True)
    audio_bytes = audio.get("bytes")
    if audio_bytes:
        source_name = Path(audio.get("path") or f"{sample_id}.audio").name
        suffix = Path(source_name).suffix or ".audio"
        raw_path = tmp_dir / f"{sample_id}{suffix}"
        raw_path.write_bytes(audio_bytes)
        convert_to_wav(raw_path, wav_path)
        return

    source_path = audio.get("path")
    if source_path:
        path = Path(source_path)
        if path.exists():
            convert_to_wav(path, wav_path)
            return

    raise SystemExit(f"Unable to export audio for {sample_id}")


def convert_to_wav(input_path: Path, output_path: Path) -> None:
    subprocess.run(
        [
            "ffmpeg",
            "-y",
            "-v",
            "error",
            "-i",
            str(input_path),
            "-ac",
            "1",
            "-ar",
            "16000",
            str(output_path),
        ],
        check=True,
    )


def download(url: str, path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp_path = path.with_suffix(path.suffix + ".tmp")
    request = urllib.request.Request(url, headers={"User-Agent": "voice-eval-engine"})
    with urllib.request.urlopen(request) as response:
        tmp_path.write_bytes(response.read())
    tmp_path.replace(path)


def write_manifest(path: Path, payload: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n")


def write_submit_json(path: Path, samples: list[dict[str, Any]]) -> None:
    payload = {
        "priority": 0,
        "repetitions": 1,
        "targets": [
            {
                "id": "openai-commit-500",
                "provider": "openai",
                "model": "gpt-realtime-whisper",
                "api_key": "replace-with-openai-key",
                "params": {
                    "commit_interval_ms": 500,
                    "chunk_ms": 100,
                    "delay": "low",
                },
                "pricing": {
                    "unit": "audio_minute",
                    "usd_per_unit": 0.017,
                },
            },
            {
                "id": "deepgram-nova3-multi-300",
                "provider": "deepgram",
                "model": "nova-3",
                "api_key": "replace-with-deepgram-key",
                "params": {
                    "language": "multi",
                    "endpointing_ms": 300,
                    "interim_results": True,
                    "chunk_ms": 100,
                },
                "pricing": {
                    "unit": "audio_minute",
                    "usd_per_unit": 0.0077,
                },
            },
        ],
        "samples": samples,
    }
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except subprocess.CalledProcessError as exc:
        print(f"Command failed: {' '.join(exc.cmd)}", file=sys.stderr)
        raise SystemExit(exc.returncode) from exc
