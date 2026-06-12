# 1.7 стоп-кран: бюджет-уведомление в Pub/Sub; cost > cap → отвязать billing от проекта (всё гаснет).
import base64, json, os
import functions_framework
from googleapiclient import discovery

TARGET = os.environ["TARGET_PROJECT"]

@functions_framework.cloud_event
def stop_billing(cloud_event):
    msg = json.loads(base64.b64decode(cloud_event.data["message"]["data"]).decode())
    cost, cap = msg.get("costAmount", 0), msg.get("budgetAmount", 0)
    if cost <= cap:
        print(f"ok: cost {cost} <= cap {cap}")
        return
    billing = discovery.build("cloudbilling", "v1", cache_discovery=False)
    name = f"projects/{TARGET}"
    info = billing.projects().getBillingInfo(name=name).execute()
    if info.get("billingEnabled"):
        billing.projects().updateBillingInfo(name=name, body={"billingAccountName": ""}).execute()
        print(f"KILL: cost {cost} > cap {cap} — billing DETACHED from {TARGET}")
    else:
        print("billing already detached")
