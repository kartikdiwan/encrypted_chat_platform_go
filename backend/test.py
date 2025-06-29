import os
import base64
import hashlib

password = "12345"

print("Passsword: ")
print(password)

salt = os.urandom(16)
print("Salt: ")
print(salt)

hashed = hashlib.pbkdf2_hmac('sha256', password.encode(), salt, 100_000)

print("Encoded Password: ")
print(password.encode())

print("Hashed Password: ")
print(hashed)

print("Salt plus Hashed Password: ")
print(salt+hashed)

sphf = base64.b64encode(salt + hashed).decode()

decoded = base64.b64decode(sphf.encode())

print("Decoded: ")
print(decoded)

salt = decoded[:16]

print("Salt: ")
print(salt)