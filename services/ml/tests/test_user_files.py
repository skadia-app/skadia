import sys
import types

import pytest

sys.modules.setdefault("aioboto3", types.ModuleType("aioboto3"))

from enrichment import user_files  # noqa: E402


@pytest.mark.asyncio
async def test_download_user_file_rejects_size_before_read(monkeypatch, tmp_path):
    monkeypatch.setenv("ML_SHADOWFS_BASE_PATH", str(tmp_path))
    (tmp_path / "user").mkdir()
    (tmp_path / "user" / "synthetic-photo.jpg").write_bytes(b"small")

    got = await user_files.download_user_file(
        "local",
        "user/synthetic-photo.jpg",
        "media",
        size_bytes=11,
        max_bytes=10,
        label="photo",
    )

    assert got is None


@pytest.mark.asyncio
async def test_download_user_file_blocks_local_path_traversal(monkeypatch, tmp_path):
    outside = tmp_path / "synthetic-outside.jpg"
    outside.write_bytes(b"secret")
    base = tmp_path / "library"
    base.mkdir()
    monkeypatch.setenv("ML_SHADOWFS_BASE_PATH", str(base))

    got = await user_files.download_user_file(
        "local",
        "../synthetic-outside.jpg",
        "media",
        size_bytes=6,
        max_bytes=100,
        label="photo",
    )

    assert got is None


@pytest.mark.asyncio
async def test_download_user_file_rejects_local_read_time_oversize_without_retry(monkeypatch, tmp_path):
    monkeypatch.setenv("ML_SHADOWFS_BASE_PATH", str(tmp_path))
    (tmp_path / "user").mkdir()
    (tmp_path / "user" / "synthetic-media.bin").write_bytes(b"01234567890")

    got = await user_files.download_user_file(
        "local",
        "user/synthetic-media.bin",
        "media",
        size_bytes=None,
        max_bytes=10,
        label="photo",
    )

    assert got is None


@pytest.mark.asyncio
async def test_download_user_file_retries_when_local_storage_mount_unavailable(monkeypatch):
    monkeypatch.delenv("ML_SHADOWFS_BASE_PATH", raising=False)
    monkeypatch.delenv("LIBRARY_BASE_PATH", raising=False)
    monkeypatch.delenv("SHADOW_FS_BASE_PATH", raising=False)

    with pytest.raises(user_files.RetryableStorageReadError):
        await user_files.download_user_file(
            "local",
            "user/synthetic-media.bin",
            "media",
            size_bytes=5,
            max_bytes=10,
            label="photo",
        )


@pytest.mark.asyncio
async def test_download_s3_file_raises_retryable_error_on_client_failure(monkeypatch):
    entered = {"called": False}

    class _BrokenS3:
        async def __aenter__(self):
            entered["called"] = True
            raise RuntimeError("s3 connection reset")

        async def __aexit__(self, exc_type, exc, tb):
            return False

    class _Session:
        def client(self, service, **kwargs):
            return _BrokenS3()

    monkeypatch.setenv("S3_ENDPOINT", "http://garage.test")
    monkeypatch.setenv("S3_ACCESS_KEY", "access")
    monkeypatch.setenv("S3_SECRET_KEY", "secret")
    monkeypatch.delenv("S3_ACCESS_KEY_FILE", raising=False)
    monkeypatch.delenv("S3_SECRET_KEY_FILE", raising=False)
    monkeypatch.setattr(user_files.aioboto3, "Session", _Session, raising=False)

    with pytest.raises(user_files.RetryableStorageReadError):
        await user_files.download_s3_user_file("bucket", "synthetic-photo.jpg", max_bytes=1024, label="photo")
    assert entered["called"] is True
