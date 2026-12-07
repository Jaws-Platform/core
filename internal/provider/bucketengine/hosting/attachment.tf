# Move the existing protected bucket addresses in the same locked backend.
# Core admits this file only for a reviewed handoff from the embedded bucket root.
moved {
  from = aws_s3_bucket.private
  to   = aws_s3_bucket.origin
}

moved {
  from = aws_s3_bucket_ownership_controls.private
  to   = aws_s3_bucket_ownership_controls.origin
}

moved {
  from = aws_s3_bucket_policy.private
  to   = aws_s3_bucket_policy.origin
}

moved {
  from = aws_s3_bucket_public_access_block.private
  to   = aws_s3_bucket_public_access_block.origin
}

moved {
  from = aws_s3_bucket_server_side_encryption_configuration.private
  to   = aws_s3_bucket_server_side_encryption_configuration.origin
}

moved {
  from = aws_s3_bucket_versioning.private
  to   = aws_s3_bucket_versioning.origin
}
