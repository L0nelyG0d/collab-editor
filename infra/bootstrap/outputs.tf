output "state_bucket" {
  description = "S3 backend bucket. S3 native lockfiles provide state locking."
  value       = aws_s3_bucket.state.id
}
