variable "queues" {
  type    = set(string)
  default = ["orders", "mails"]
}

resource "terraform_data" "queue" {
  for_each = var.queues
  input    = each.key
}

output "queues" {
  value = [for q in terraform_data.queue : q.input]
}
